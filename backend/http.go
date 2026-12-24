package backend

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/desx/bittle/host"
)

// HTTPOptions configure an HTTP model.
type HTTPOptions struct {
	URL   string // up to and including the version, such as http://127.0.0.1:11434/v1
	Model string // sent as "model"; empty: none is sent, for endpoints with one model

	// Headers is asked before each request for the headers that log in, such
	// as those the connections module makes from a login. They are added after
	// the key's. An error fails the request as a LoginError.
	Headers func() (http.Header, error)
	// A key, sent as "Authorization: Bearer KEY", read again at each request
	// from an environment variable or a file the application names. The key
	// itself is never an option, so it is never written down with them.
	KeyEnv, KeyFile string

	Body     map[string]any // more fields of the request body, such as reasoning_effort
	Silence  time.Duration  // the longest wait for the answer or its next bytes; default 120 s
	MaxReply int            // the longest reply in bytes; default 4 MiB
	Client   *http.Client   // default: one that follows no redirects
}

// HTTP is a model behind an OpenAI-style chat-completions endpoint. It asks
// for a stream of server-sent events and also takes a whole JSON answer.
type HTTP struct {
	o   HTTPOptions
	url string
}

// ErrSilent is the error, wrapped, of a reply that stopped arriving.
var ErrSilent = errors.New("nothing arrived from the endpoint")

// noRedirects is the default client. A redirect would carry the login's
// headers to wherever it points; it fails instead, as an answer that is not 200.
var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// NewHTTP checks the options and fills in the defaults.
func NewHTTP(o HTTPOptions) (*HTTP, error) {
	url := strings.TrimRight(strings.TrimSpace(o.URL), "/")
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return nil, errors.New("the url must start with http:// or https://")
	}
	if !strings.HasSuffix(url, "/chat/completions") {
		url += "/chat/completions"
	}
	if o.Silence < 0 || o.MaxReply < 0 {
		return nil, errors.New("silence and the reply size limit can't be below 0")
	}
	if o.Silence == 0 {
		o.Silence = 120 * time.Second
	}
	if o.MaxReply == 0 {
		o.MaxReply = 4 << 20
	}
	if o.Client == nil {
		o.Client = noRedirects
	}
	return &HTTP{o: o, url: url}, nil
}

// Chat asks the endpoint and streams the reply's text to part. It returns
// soon after ctx ends, and gives up when nothing arrives for the silence
// limit. A reply that is not whole is an error: half a program can be valid
// bash and do something else than the whole one. No error text holds a
// header's value.
func (m *HTTP) Chat(ctx context.Context, r host.Request, part func(text string)) (host.Reply, error) {
	sent, err := m.headers()
	if err != nil {
		return host.Reply{}, err
	}
	quiet, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	silent := fmt.Errorf("%w for %v", ErrSilent, m.o.Silence)
	watch := time.AfterFunc(m.o.Silence, func() { cancel(silent) })
	defer watch.Stop()
	reply, err := m.chat(quiet, r, sent, part, func() { watch.Reset(m.o.Silence) })
	switch {
	case err == nil:
	case ctx.Err() != nil:
		err = ctx.Err()
	case context.Cause(quiet) == silent:
		err = silent
	}
	return reply, hide(err, sent)
}

// MaxKeyFile is the largest key file ReadKeyFile reads.
const MaxKeyFile = 64 << 10

// ReadKeyFile reads a key from a file, trimmed of spaces: a regular file of
// at most MaxKeyFile bytes, opened without following a symbolic link where
// the system can (O_NOFOLLOW). Its error names neither the file's content
// nor the system's own message, which can hold the path's target.
func ReadKeyFile(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|keyFileFlags, 0)
	if err != nil {
		return "", errors.New("the key file can't be read (missing, not allowed, or a symbolic link)")
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return "", errors.New("the key file is not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxKeyFile+1))
	switch {
	case err != nil:
		return "", errors.New("the key file can't be read")
	case len(b) > MaxKeyFile:
		return "", fmt.Errorf("the key file is larger than %d bytes", MaxKeyFile)
	}
	return strings.TrimSpace(string(b)), nil
}

// headers gathers what logs in: the key, then the Headers option's.
func (m *HTTP) headers() (http.Header, error) {
	h := http.Header{}
	key, from := "", ""
	switch {
	case m.o.KeyEnv != "":
		key, from = os.Getenv(m.o.KeyEnv), "the environment variable "+m.o.KeyEnv
	case m.o.KeyFile != "":
		k, err := ReadKeyFile(m.o.KeyFile)
		if err != nil {
			return nil, &LoginError{Msg: err.Error()}
		}
		key, from = k, "the key file "+m.o.KeyFile
	}
	if from != "" {
		if key = strings.TrimSpace(key); key == "" {
			return nil, &LoginError{Msg: from + " holds no key"}
		}
		h.Set("Authorization", "Bearer "+key)
	}
	if m.o.Headers != nil {
		more, err := m.o.Headers()
		if err != nil {
			return nil, &LoginError{Msg: err.Error()}
		}
		for k, v := range more {
			h[http.CanonicalHeaderKey(k)] = v
		}
	}
	return h, nil
}

type wireMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// wireChunk covers both a streamed piece (delta) and a whole answer (message).
type wireChunk struct {
	Choices []struct {
		Delta   struct{ Content string }
		Message struct{ Content string }
		Finish  string `json:"finish_reason"`
	}
	Usage *struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
		Total      int `json:"total_tokens"`
	}
	Error json.RawMessage
}

func (m *HTTP) chat(ctx context.Context, r host.Request, sent http.Header, part func(string), heard func()) (host.Reply, error) {
	body := map[string]any{}
	for k, v := range m.o.Body {
		body[k] = v
	}
	body["stream"] = true
	body["stream_options"] = map[string]any{"include_usage": true}
	if m.o.Model != "" {
		body["model"] = m.o.Model
	}
	if r.MaxTokens > 0 {
		body["max_tokens"] = r.MaxTokens
	}
	msgs := make([]wireMessage, 0, len(r.Messages)+1)
	if r.System != "" {
		msgs = append(msgs, wireMessage{"system", r.System})
	}
	for _, msg := range r.Messages {
		msgs = append(msgs, wireMessage{msg.Role, msg.Text})
	}
	body["messages"] = msgs
	data, err := json.Marshal(body)
	if err != nil {
		return host.Reply{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.url, bytes.NewReader(data))
	if err != nil {
		return host.Reply{}, err
	}
	for k, v := range sent {
		req.Header[k] = v
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	resp, err := m.o.Client.Do(req)
	if err != nil {
		return host.Reply{}, err
	}
	defer resp.Body.Close()
	heard()
	in := &heardReader{r: resp.Body, heard: heard}
	if resp.StatusCode != http.StatusOK {
		return host.Reply{}, statusError(resp, in)
	}

	var a answer
	a.max, a.part = m.o.MaxReply, part
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		limit := a.max + 64<<10 // the reply and its JSON around it
		b, err := io.ReadAll(io.LimitReader(in, int64(limit)+1))
		if err != nil {
			return host.Reply{}, err
		}
		if len(b) > limit {
			return host.Reply{}, a.tooLong()
		}
		var c wireChunk
		if err := json.Unmarshal(b, &c); err != nil {
			return host.Reply{}, fmt.Errorf("unreadable answer: %w", err)
		}
		if err := a.take(&c); err != nil {
			return host.Reply{}, err
		}
		return a.reply(true)
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), a.max+64<<10) // one line holds one piece, at most the whole reply
	for sc.Scan() {
		d, ok := strings.CutPrefix(sc.Text(), "data:")
		if d = strings.TrimSpace(d); !ok || d == "" {
			continue // a comment, an event name or a keep-alive
		}
		if d == "[DONE]" {
			return a.reply(true)
		}
		var c wireChunk
		if err := json.Unmarshal([]byte(d), &c); err != nil {
			return host.Reply{}, fmt.Errorf("unreadable piece of the answer: %w", err)
		}
		if err := a.take(&c); err != nil {
			return host.Reply{}, err
		}
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		return host.Reply{}, a.tooLong()
	}
	if sc.Err() != nil {
		return host.Reply{}, sc.Err()
	}
	return a.reply(false)
}

// answer gathers a reply from its pieces.
type answer struct {
	text   strings.Builder
	tokens int
	finish string
	max    int
	part   func(string)
}

func (a *answer) take(c *wireChunk) error {
	if len(c.Error) > 0 && string(c.Error) != "null" {
		return fmt.Errorf("the endpoint reported an error: %s", errorText(c.Error))
	}
	if u := c.Usage; u != nil {
		a.tokens = u.Total
		if a.tokens == 0 {
			a.tokens = u.Prompt + u.Completion
		}
	}
	if len(c.Choices) == 0 {
		return nil
	}
	if f := c.Choices[0].Finish; f != "" {
		a.finish = f
	}
	s := c.Choices[0].Delta.Content + c.Choices[0].Message.Content
	if a.text.Len()+len(s) > a.max {
		return a.tooLong()
	}
	if s != "" {
		a.text.WriteString(s)
		a.part(s)
	}
	return nil
}

func (a *answer) tooLong() error {
	return fmt.Errorf("the reply passed the size limit of %d bytes", a.max)
}

// reply refuses a reply that is not all there.
func (a *answer) reply(ended bool) (host.Reply, error) {
	out := host.Reply{Text: a.text.String(), Tokens: a.tokens}
	switch {
	case a.finish == "length":
		return out, errors.New("the endpoint cut the reply off at its length limit")
	case out.Text == "":
		return out, errors.New("the endpoint sent an empty reply")
	case !ended && a.finish == "":
		return out, errors.New("the endpoint ended the reply before it was complete")
	}
	return out, nil
}

// heardReader tells of every byte that arrives, for the silence limit.
type heardReader struct {
	r     io.Reader
	heard func()
}

func (h *heardReader) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	if n > 0 {
		h.heard()
	}
	return n, err
}

// statusError makes an answer that is not 200 into an error: a LoginError
// for 401 and 403, a QuotaError for 429. It names the status and the
// body's message, if it has one; never the body itself.
func statusError(resp *http.Response, body io.Reader) error {
	b, _ := io.ReadAll(io.LimitReader(body, 64<<10))
	msg := "the endpoint answered " + resp.Status
	if s := errorText(b); s != "" {
		msg += ": " + s
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return &LoginError{Msg: msg}
	case http.StatusTooManyRequests:
		q := &QuotaError{Msg: msg}
		ra := resp.Header.Get("Retry-After")
		if s, err := strconv.Atoi(ra); err == nil {
			q.Until = time.Now().Add(time.Duration(s) * time.Second)
		} else if t, err := http.ParseTime(ra); err == nil {
			q.Until = t
		}
		return q
	}
	return errors.New(msg)
}

// errorText finds the message in an error body: {"message": "..."},
// {"error": {"message": "..."}} or {"error": "..."}, decoded from its JSON
// first, so an escaped echo (\u0061...) is plain text when it is scrubbed.
// A body without one gives "": a raw body is never shown, since it may
// echo anything in any form.
func errorText(b []byte) string {
	var s string
	if json.Unmarshal(b, &s) == nil { // the value of "error" in a stream
		return snip(s)
	}
	var e struct{ Error, Message json.RawMessage }
	if json.Unmarshal(b, &e) != nil {
		return ""
	}
	var inner struct{ Message json.RawMessage }
	switch {
	case json.Unmarshal(e.Error, &s) == nil && s != "":
	case json.Unmarshal(e.Error, &inner) == nil && json.Unmarshal(inner.Message, &s) == nil && s != "":
	case json.Unmarshal(e.Message, &s) == nil:
	}
	return snip(s)
}

func snip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 500 {
		s = strings.ToValidUTF8(s[:500], "") + "…"
	}
	return s
}

// hide takes every header value that was sent out of an error's text, in
// case the endpoint echoed one back.
func hide(err error, sent http.Header) error {
	if err == nil {
		return nil
	}
	var secrets []string
	for _, vs := range sent {
		for _, v := range vs {
			secrets = append(secrets, v)
			secrets = append(secrets, strings.Fields(v)...) // the key without "Bearer"
		}
	}
	clean := func(s string) string {
		for _, v := range secrets {
			if len(v) >= 6 {
				s = strings.ReplaceAll(s, v, "[hidden]")
			}
		}
		return s
	}
	var login *LoginError
	var quota *QuotaError
	switch {
	case errors.As(err, &login):
		return &LoginError{Msg: clean(login.Msg)}
	case errors.As(err, &quota):
		return &QuotaError{Until: quota.Until, Msg: clean(quota.Msg)}
	}
	if s := clean(err.Error()); s != err.Error() {
		return errors.New(s)
	}
	return err
}

var _ host.Model = (*HTTP)(nil)
