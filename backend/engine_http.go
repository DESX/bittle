package backend

// The old engine's kind; see engine.go.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/desx/bittle/host"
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
			url := c.Options["url"]
			if _, err := NewHTTP(HTTPOptions{URL: url}); err != nil {
				return nil, err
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
	silence time.Duration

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

// Chat asks through the host-facing adapter, made anew for each request
// since the model and effort are the request's.
func (b *httpBackend) Chat(ctx context.Context, r Request, onText func(string)) (Reply, error) {
	model := r.Model
	if model == "" {
		model = b.opt["model"]
	}
	body := map[string]any{}
	if r.Effort != "" {
		body["reasoning_effort"] = r.Effort
	}
	m, err := NewHTTP(HTTPOptions{URL: b.url, Model: model, Body: body, Silence: b.silence, Headers: b.headers})
	if err != nil {
		return Reply{}, err
	}
	msgs := make([]host.Message, len(r.Messages))
	for i, msg := range r.Messages {
		msgs[i] = host.Message{Role: msg.Role, Text: msg.Text}
	}
	rep, err := m.Chat(ctx, host.Request{Messages: msgs}, onText)
	return Reply{Text: rep.Text, Used: int64(rep.Tokens), Limit: b.limit}, err
}

func (b *httpBackend) headers() (http.Header, error) {
	b.mu.Lock()
	cred := b.cred
	b.mu.Unlock()
	h := http.Header{}
	switch {
	case cred != nil:
		for k, v := range cred.Headers {
			h.Set(k, v)
		}
	case b.envKey() != "":
		h.Set("Authorization", "Bearer "+b.envKey())
	case b.NeedsLogin():
		return nil, errors.New("not logged in")
	}
	return h, nil
}
