package backend

// The old engine's kind; see engine.go.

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
	"sync"
	"time"
)

// engineHTTP is the kind for chat-completions endpoints: POST a list of messages,
// get the reply as a stream of server-sent events.
func engineHTTP() Kind {
	return Kind{
		Name:  "http",
		Label: "Chat completions endpoint (HTTP)",
		Options: []Field{
			{Name: "url", Label: "Endpoint URL", Desc: "Up to and including the version, such as http://localhost:8000/v1"},
			{Name: "model", Label: "Model", Desc: "Used by sessions that don't name one", Optional: true},
			{Name: "limit", Label: "Context size in tokens", Optional: true},
			{Name: "login", Label: "Login", Words: []string{"needed", "none"}, Default: "needed"},
			{Name: "silence", Label: "Seconds without a piece of the reply before it is given up", Optional: true, Default: "120"},
			{Name: "key_env", Label: "Environment variable holding the key", Desc: "Read at each request; then no login is needed", Optional: true},
		},
		Methods: []Method{{
			Name: "key", Label: "API key",
			Fields: []Field{{Name: "key", Label: "Key", Secret: true}},
			Do: func(_ context.Context, _ Conn, v map[string]string) (Credential, error) {
				key := strings.TrimSpace(v["key"])
				if key == "" {
					return Credential{}, errors.New("the key is empty")
				}
				note := "key set"
				if len(key) > 12 {
					note = "key ending " + key[len(key)-4:]
				}
				return Credential{Headers: map[string]string{"Authorization": "Bearer " + key}, Note: note}, nil
			},
		}},
		New: func(c Conn) (Backend, error) {
			url := strings.TrimRight(strings.TrimSpace(c.Options["url"]), "/")
			if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
				return nil, errors.New("url must start with http:// or https://")
			}
			if !strings.HasSuffix(url, "/chat/completions") {
				url += "/chat/completions"
			}
			limit, _ := strconv.ParseInt(c.Options["limit"], 10, 64)
			silence := 120 * time.Second
			if s := strings.TrimSpace(c.Options["silence"]); s != "" {
				n, err := strconv.ParseFloat(s, 64)
				if err != nil || n <= 0 {
					return nil, errors.New("silence must be a number of seconds above 0")
				}
				silence = time.Duration(n * float64(time.Second))
			}
			return &httpBackend{url: url, opt: c.Options, limit: limit, silence: silence}, nil
		},
	}
}

type httpBackend struct {
	url     string
	opt     map[string]string
	limit   int64
	silence time.Duration // the longest wait for the answer or its next piece

	mu   sync.Mutex
	cred *Credential
}

func (b *httpBackend) SetCredential(c *Credential) {
	b.mu.Lock()
	b.cred = c
	b.mu.Unlock()
}

func (b *httpBackend) envKey() string {
	if n := b.opt["key_env"]; n != "" {
		return os.Getenv(n)
	}
	return ""
}

func (b *httpBackend) NeedsLogin() bool { return b.opt["login"] != "none" && b.envKey() == "" }

type wireUsage struct {
	Total int64 `json:"total_tokens"`
}

// wireChunk covers both a streamed piece (delta) and a whole answer (message).
type wireChunk struct {
	Choices []struct {
		Delta   struct{ Content string }
		Message struct{ Content string }
		Finish  string `json:"finish_reason"`
	}
	Usage *wireUsage
	Error json.RawMessage
}

// Chat gives up when nothing arrives for b.silence: an endpoint that takes the
// connection and never answers would hold the session for good.
func (b *httpBackend) Chat(ctx context.Context, r Request, onText func(string)) (Reply, error) {
	quiet, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	silent := fmt.Errorf("nothing arrived from the endpoint for %v", b.silence)
	watch := time.AfterFunc(b.silence, func() { cancel(silent) })
	defer watch.Stop()
	reply, err := b.chat(quiet, r, onText, func() { watch.Reset(b.silence) })
	if err != nil && ctx.Err() == nil && context.Cause(quiet) == silent {
		err = silent
	}
	return reply, err
}

func (b *httpBackend) chat(ctx context.Context, r Request, onText func(string), heard func()) (Reply, error) {
	type msg struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	model := r.Model
	if model == "" {
		model = b.opt["model"]
	}
	body := map[string]any{"stream": true, "stream_options": map[string]any{"include_usage": true}}
	if model != "" {
		body["model"] = model
	}
	if r.Effort != "" {
		body["reasoning_effort"] = r.Effort
	}
	msgs := make([]msg, len(r.Messages))
	for i, m := range r.Messages {
		msgs[i] = msg{m.Role, m.Text}
	}
	body["messages"] = msgs
	data, err := json.Marshal(body)
	if err != nil {
		return Reply{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url, bytes.NewReader(data))
	if err != nil {
		return Reply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	b.mu.Lock()
	cred := b.cred
	b.mu.Unlock()
	if cred != nil {
		for k, v := range cred.Headers {
			req.Header.Set(k, v)
		}
	} else if key := b.envKey(); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	} else if b.NeedsLogin() {
		return Reply{}, &LoginError{Msg: "not logged in"}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Reply{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Reply{}, statusError(resp)
	}
	var text strings.Builder
	out := Reply{Limit: b.limit}
	finished, why := false, ""
	take := func(c *wireChunk) error {
		if len(c.Error) > 0 && string(c.Error) != "null" {
			return fmt.Errorf("the endpoint reported: %s", snip(string(c.Error)))
		}
		if c.Usage != nil {
			out.Used = c.Usage.Total
		}
		if len(c.Choices) > 0 {
			if f := c.Choices[0].Finish; f != "" {
				finished, why = true, f
			}
			s := c.Choices[0].Delta.Content + c.Choices[0].Message.Content
			if s != "" {
				text.WriteString(s)
				onText(s)
			}
		}
		return nil
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		var c wireChunk
		if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
			return Reply{}, fmt.Errorf("unreadable answer: %w", err)
		}
		if err := take(&c); err != nil {
			return Reply{}, err
		}
		out.Text = text.String()
		return out, whole(out.Text, true, why)
	}
	rd := bufio.NewReader(resp.Body)
	for done := false; !done; {
		line, err := rd.ReadString('\n')
		heard()
		if d, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "data:"); ok {
			d = strings.TrimSpace(d)
			if d == "[DONE]" {
				done, finished = true, true
			} else if d != "" {
				var c wireChunk
				if jerr := json.Unmarshal([]byte(d), &c); jerr != nil {
					return Reply{}, fmt.Errorf("unreadable piece of the answer: %w", jerr)
				}
				if terr := take(&c); terr != nil {
					return Reply{}, terr
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return Reply{}, err
		}
	}
	out.Text = text.String()
	return out, whole(out.Text, finished, why)
}

// whole refuses a reply that is not all there: half a script can be valid
// bash and do something else than the whole one.
func whole(text string, finished bool, why string) error {
	switch {
	case why == "length":
		return errors.New("the endpoint cut the reply off at its length limit")
	case text == "":
		return errors.New("the endpoint sent an empty reply")
	case !finished:
		return errors.New("the endpoint ended the reply before it was complete")
	}
	return nil
}

func snip(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 500 {
		s = strings.ToValidUTF8(s[:500], "") + "…"
	}
	return s
}

func statusError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	msg := resp.Status + " " + snip(string(b))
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
