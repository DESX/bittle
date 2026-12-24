package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/desx/bittle/host"
)

var hello = host.Request{System: "be brief", Messages: []host.Message{{Role: "user", Text: "hi"}}}

// sse writes one server-sent event and flushes it.
func sse(w http.ResponseWriter, data string) {
	fmt.Fprintf(w, "data: %s\n\n", data)
	w.(http.Flusher).Flush()
}

func piece(s string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": s}}}})
	return string(b)
}

func newHTTP(t *testing.T, o HTTPOptions) *HTTP {
	t.Helper()
	m, err := NewHTTP(o)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// chatWithin fails the test if Chat takes longer than d.
func chatWithin(t *testing.T, d time.Duration, ctx context.Context, m *HTTP, part func(string)) (host.Reply, error) {
	t.Helper()
	began := time.Now()
	rep, err := m.Chat(ctx, hello, part)
	if took := time.Since(began); took > d {
		t.Errorf("Chat took %v, more than %v", took, d)
	}
	return rep, err
}

// A streamed reply comes in parts, with the context size from usage, and the
// request carries the system prompt, the cap, the key and the login's headers.
func TestHTTPStream(t *testing.T) {
	var body map[string]any
	var auth, login string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		auth, login = r.Header.Get("Authorization"), r.Header.Get("X-Login")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": keep-alive\n\n")
		for _, s := range []string{"echo ", "hello", "\n"} {
			sse(w, piece(s))
		}
		sse(w, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
		sse(w, `{"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":2,"total_tokens":42}}`)
		sse(w, "[DONE]")
	}))
	defer srv.Close()
	t.Setenv("BACKEND_TEST_KEY", " sk-test-key \n")
	m := newHTTP(t, HTTPOptions{URL: srv.URL + "/v1/", Model: "m1", KeyEnv: "BACKEND_TEST_KEY",
		Headers: func() (http.Header, error) { return http.Header{"X-Login": {"yes"}}, nil },
		Body:    map[string]any{"temperature": 0}})
	var parts []string
	rep, err := m.Chat(context.Background(), host.Request{System: "sys", MaxTokens: 50,
		Messages: []host.Message{{Role: "user", Text: "hi"}}}, func(s string) { parts = append(parts, s) })
	if err != nil {
		t.Fatal(err)
	}
	if rep.Text != "echo hello\n" || rep.Tokens != 42 || len(parts) != 3 {
		t.Errorf("reply %+v, parts %q", rep, parts)
	}
	if auth != "Bearer sk-test-key" || login != "yes" {
		t.Errorf("headers: %q %q", auth, login)
	}
	msgs, _ := json.Marshal(body["messages"])
	if body["model"] != "m1" || body["max_tokens"] != 50.0 || body["stream"] != true || body["temperature"] != 0.0 ||
		string(msgs) != `[{"content":"sys","role":"system"},{"content":"hi","role":"user"}]` {
		t.Errorf("body: %v", body)
	}
}

// An endpoint that ignores "stream" and answers in one JSON object is read too.
func TestHTTPWhole(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ls"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":1}}`)
	}))
	defer srv.Close()
	rep, err := newHTTP(t, HTTPOptions{URL: srv.URL}).Chat(context.Background(), hello, func(string) {})
	if err != nil || rep.Text != "ls" || rep.Tokens != 8 {
		t.Errorf("%+v %v", rep, err)
	}
}

// hang streams one part and then sends nothing until the request is gone.
func hang(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	sse(w, piece("sleep "))
	<-r.Context().Done()
}

// A stream that stops arriving is given up after the silence limit.
func TestHTTPSilentStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(hang))
	defer srv.Close()
	var got string
	_, err := chatWithin(t, 2*time.Second, context.Background(), newHTTP(t, HTTPOptions{URL: srv.URL, Silence: 300 * time.Millisecond}),
		func(s string) { got += s })
	if !errors.Is(err, ErrSilent) || got != "sleep " {
		t.Errorf("error %v, parts %q", err, got)
	}
}

// An endpoint that takes the connection and never answers is given up too.
func TestHTTPNeverAnswers(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	m := newHTTP(t, HTTPOptions{URL: "http://" + l.Addr().String() + "/v1", Silence: 300 * time.Millisecond})
	_, err = chatWithin(t, 2*time.Second, context.Background(), m, func(string) {})
	if !errors.Is(err, ErrSilent) || !strings.Contains(err.Error(), "for 300ms") {
		t.Errorf("error: %v", err)
	}
}

// A cancel during a stream ends Chat at once, long before the silence limit.
func TestHTTPCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(hang))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	m := newHTTP(t, HTTPOptions{URL: srv.URL})
	_, err := chatWithin(t, time.Second, ctx, m, func(string) { go cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error: %v", err)
	}
}

// Error answers become clear errors, typed for a login and a quota, and
// never hold the key or a header's value, even when the endpoint echoes them.
func TestHTTPErrors(t *testing.T) {
	const key, token = "sk-very-secret-key", "login-token-123456"
	dir := t.TempDir()
	file := filepath.Join(dir, "key")
	os.WriteFile(file, []byte(key+"\n"), 0o600)
	for _, c := range []struct {
		code       int
		body, want string
	}{
		{401, `{"error":{"message":"bad key %s","type":"auth"}}`, "login needed: the endpoint answered 401 Unauthorized: bad key"},
		{429, `{"error":"slow down %s"}`, "quota until"},
		{500, `{"message":"it broke, %s"}`, "the endpoint answered 500 Internal Server Error: it broke"},
		{502, `<html>bad gateway %s</html>`, "502 Bad Gateway"},
		{500, `{"detail":"%s"}`, "the endpoint answered 500 Internal Server Error"},
		{400, `{"error":{"message":7,"echo":"%s"}}`, "the endpoint answered 400 Bad Request"},
		// An echo escaped in JSON is decoded, then scrubbed.
		{500, `{"message":"bad \u0073\u006b\u002d\u0076ery-secret-key and %s"}`, "500 Internal Server Error: bad [hidden] and"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(c.code)
			fmt.Fprintf(w, c.body, r.Header.Get("Authorization")+" "+r.Header.Get("X-Token"))
		}))
		m := newHTTP(t, HTTPOptions{URL: srv.URL, KeyFile: file,
			Headers: func() (http.Header, error) { return http.Header{"X-Token": {token}}, nil }})
		_, err := m.Chat(context.Background(), hello, func(string) {})
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), token) ||
			strings.Contains(err.Error(), "html") || strings.Contains(err.Error(), "{") {
			t.Errorf("%d: %v", c.code, err)
			continue
		}
		var login *LoginError
		var quota *QuotaError
		if c.code == 401 && !errors.As(err, &login) {
			t.Errorf("401 is not a LoginError: %T", err)
		}
		if c.code == 429 && (!errors.As(err, &quota) || time.Until(quota.Until) < 20*time.Second) {
			t.Errorf("429: %#v", err)
		}
	}

	// A missing key and a failing login are LoginErrors, before any request.
	t.Setenv("BACKEND_EMPTY_KEY", "")
	for _, o := range []HTTPOptions{
		{URL: "http://127.0.0.1:9", KeyEnv: "BACKEND_EMPTY_KEY"},
		{URL: "http://127.0.0.1:9", KeyFile: filepath.Join(dir, "none")},
		{URL: "http://127.0.0.1:9", Headers: func() (http.Header, error) { return nil, errors.New("expired") }},
	} {
		var login *LoginError
		if _, err := newHTTP(t, o).Chat(context.Background(), hello, func(string) {}); !errors.As(err, &login) {
			t.Errorf("%+v: %v", o, err)
		}
	}

	// A redirect is not followed: it would carry the login elsewhere.
	var followed atomic.Bool
	far := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Store(true) }))
	defer far.Close()
	near := httptest.NewServer(http.RedirectHandler(far.URL, http.StatusTemporaryRedirect))
	defer near.Close()
	if _, err := newHTTP(t, HTTPOptions{URL: near.URL}).Chat(context.Background(), hello, func(string) {}); err == nil || followed.Load() {
		t.Errorf("redirect: %v, followed %v", err, followed.Load())
	}
	for _, o := range []HTTPOptions{{URL: "ftp://x"}, {URL: "http://x", Silence: -1}, {URL: "http://x", MaxReply: -1}} {
		if _, err := NewHTTP(o); err == nil {
			t.Errorf("%+v was taken", o)
		}
	}
}

// A stream that is broken or not whole is an error, never a reply.
func TestHTTPBadStream(t *testing.T) {
	for _, c := range []struct{ stream, want string }{
		{"data: {not json\n\n", "unreadable piece"},
		{"data: " + piece("rm -rf") + "\n\n", "before it was complete"},
		{"data: " + piece("echo") + "\n\ndata: {\"choices\":[{\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n", "length limit"},
		{"data: {\"error\":{\"message\":\"overloaded\"}}\n\n", "reported an error: overloaded"},
		{"data: [DONE]\n\n", "empty reply"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, c.stream)
		}))
		_, err := newHTTP(t, HTTPOptions{URL: srv.URL}).Chat(context.Background(), hello, func(string) {})
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v", c.stream, err)
		}
	}
}

// A very large reply is cut off at the size limit, and the endpoint is left
// long before it has sent it all: memory stays bounded.
func TestHTTPLarge(t *testing.T) {
	const limit = 1 << 20
	chunk := strings.Repeat("x", 32<<10)
	for name, write := range map[string]func(w http.ResponseWriter) error{
		"many pieces": func(w http.ResponseWriter) error {
			_, err := fmt.Fprintf(w, "data: %s\n\n", piece(chunk))
			return err
		},
		"one line": func(w http.ResponseWriter) error {
			_, err := io.WriteString(w, chunk)
			return err
		},
	} {
		var sent atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			if name == "one line" {
				io.WriteString(w, "data: ")
			}
			for sent.Load() < 1<<30 && write(w) == nil {
				sent.Add(int64(len(chunk)))
			}
		}))
		_, err := newHTTP(t, HTTPOptions{URL: srv.URL, MaxReply: limit}).Chat(context.Background(), hello, func(string) {})
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), "size limit of 1048576 bytes") {
			t.Errorf("%s: %v", name, err)
		}
		if s := sent.Load(); s > 64<<20 {
			t.Errorf("%s: the endpoint sent %d bytes", name, s)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"%s"}}]}`, strings.Repeat("y", 2*limit))
	}))
	defer srv.Close()
	if _, err := newHTTP(t, HTTPOptions{URL: srv.URL, MaxReply: limit}).Chat(context.Background(), hello, func(string) {}); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Errorf("whole: %v", err)
	}
}

// A key file is a regular file of at most 64 KiB, and on unix not a link.
func TestReadKeyFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "key")
	os.WriteFile(good, []byte(" sk-key-123456\n"), 0o600)
	big := filepath.Join(dir, "big")
	os.WriteFile(big, make([]byte, MaxKeyFile+1), 0o600)
	if k, err := ReadKeyFile(good); err != nil || k != "sk-key-123456" {
		t.Errorf("a good file: %q %v", k, err)
	}
	fifo := filepath.Join(dir, "fifo")
	if runtime.GOOS != "windows" {
		exec.Command("mkfifo", fifo).Run()
	}
	for _, p := range []string{big, dir, filepath.Join(dir, "none"), fifo} {
		if _, err := ReadKeyFile(p); err == nil {
			t.Errorf("%s was read", p)
		}
	}
	link := filepath.Join(dir, "link")
	if runtime.GOOS != "windows" && os.Symlink(good, link) == nil {
		if _, err := ReadKeyFile(link); err == nil {
			t.Error("a symbolic link was followed")
		}
	}
}
