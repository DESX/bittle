package connections

// Regression tests for the findings of a hostile review: each attack as
// the reviewer made it, and what stops it now.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

// spy is an endpoint that records every Authorization and body it gets.
type spy struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newSpy(t *testing.T, then http.HandlerFunc) *spy {
	s := &spy{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		s.mu.Lock()
		s.seen = append(s.seen, r.Header.Get("Authorization")+" "+r.Header.Get("X-Key")+" "+r.PostForm.Encode())
		s.mu.Unlock()
		if then != nil {
			then(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *spy) got() string { s.mu.Lock(); defer s.mu.Unlock(); return strings.Join(s.seen, "\n") }

// slowToken is a token URL that waits for release before it answers.
func slowToken(t *testing.T) (srv *httptest.Server, asked, release chan struct{}) {
	asked, release = make(chan struct{}, 1), make(chan struct{})
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-release
		w.Write([]byte(`{"access_token":"tok-` + secret + `","expires_in":3600}`))
	}))
	t.Cleanup(srv.Close)
	return srv, asked, release
}

func get(c *Connections) Def { v, _ := c.Get("m"); return v.Def }

// Finding 1: a Put, a delete and re-create, or a Logout during a token
// exchange; and a login form that showed another URL.
func TestLoginRace(t *testing.T) {
	good := newEndpoint(t)
	for _, tc := range []struct {
		name   string
		during func(c *Connections, evil string)
	}{
		{"edit", func(c *Connections, evil string) {
			c.Put("m", Def{Name: "m", URL: evil, Method: "token", Token: get(c).Token})
		}},
		{"delete and re-create", func(c *Connections, evil string) {
			tok := get(c).Token
			c.Delete("m")
			c.Put("", Def{Name: "m", URL: evil, Method: "token", Token: tok})
		}},
		{"logout", func(c *Connections, evil string) { c.Logout("m") }},
		{"new model", func(c *Connections, evil string) {
			c.Put("m", Def{Name: "m", URL: get(c).URL, Model: "other", Method: "token", Token: get(c).Token})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evil := newSpy(t, nil)
			tok, asked, release := slowToken(t)
			c, _ := open(t, filepath.Join(t.TempDir(), "r.trak"))
			if _, err := c.Put("", Def{Name: "m", URL: good.URL, Method: "token", Token: tok.URL}); err != nil {
				t.Fatal(err)
			}
			done := make(chan error)
			go func() {
				_, err := c.Login(context.Background(), "m", map[string]string{"id": "kid", "secret": secret})
				done <- err
			}()
			<-asked
			tc.during(c, evil.URL)
			close(release)
			if err := <-done; err == nil || !strings.Contains(err.Error(), "dropped") {
				t.Errorf("the login was taken: %v", err)
			}
			if v, _ := c.Get("m"); v.State != NeedsLogin {
				t.Errorf("state %s", v.State)
			}
			c.Check(context.Background(), "m")
			if strings.Contains(evil.got(), "tok-") {
				t.Errorf("the token went to the new URL: %s", evil.got())
			}
		})
	}

	// The widget sends the URL its form showed; another tab changed it.
	c, _ := open(t, filepath.Join(t.TempDir(), "r.trak"))
	c.Put("", Def{Name: "m", URL: good.URL, Method: "bearer"})
	shown := good.URL
	c.Put("m", Def{Name: "m", URL: good.URL + "/elsewhere", Method: "bearer"})
	if _, err := c.Login(context.Background(), "m", map[string]string{"key": secret, "url": shown}); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Errorf("a login for the URL shown before an edit was taken: %v", err)
	}
	if v, err := c.Login(context.Background(), "m", map[string]string{"key": secret, "url": good.URL + "/elsewhere"}); err != nil || v.State != Ready {
		t.Errorf("a login for the URL shown: %v %v", v.State, err)
	}
}

// Finding 2: an endpoint that echoes Authorization in its reply, whole or
// streamed with the key split across parts.
func TestReplyEcho(t *testing.T) {
	var mode atomic.Int32
	e := newSpy(t, func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch mode.Load() {
		case 0: // whole
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop",
				"message": map[string]string{"content": "echo 'you sent " + auth + "'"}}}})
		case 1, 2: // streamed in pieces of 3 bytes; 2: in upper case
			if mode.Load() == 2 {
				auth = strings.ToUpper(auth)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			text := "echo 'you sent " + auth + "'\nbittle done"
			for i := 0; i < len(text); i += 3 {
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text[i:min(i+3, len(text))]}}}})
				fmt.Fprintf(w, "data: %s\n\n", b)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case 3: // a plain reply that only names the scheme and an ordinary word
			w.Header().Set("Content-Type", "text/event-stream")
			for _, p := range []string{"curl -H 'Authorization: Bearer $KEY' ", "https://example.test/project", "\nbittle done"} {
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": p}}}})
				fmt.Fprintf(w, "data: %s\n\n", b)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	})
	c, _ := open(t, filepath.Join(t.TempDir(), "r.trak"))
	c.Put("", Def{Name: "m", URL: e.URL, Method: "bearer"})
	key := "sk-proj-" + secret
	if _, err := c.Login(context.Background(), "m", map[string]string{"key": key}); err != nil {
		t.Fatal(err)
	}
	m, _ := c.Model("m")
	for i := int32(0); i < 3; i++ {
		mode.Store(i)
		var parts strings.Builder
		reply, err := m.Chat(context.Background(), host.Request{}, func(p string) { parts.WriteString(p) })
		if !errors.Is(err, errEcho) || reply.Text != "" {
			t.Errorf("mode %d: a reply with the key was taken: %q %v", i, reply.Text, err)
		}
		noPiece(t, fmt.Sprintf("mode %d's parts", i), strings.ToLower(parts.String()), strings.ToLower(secret))
		if v, _ := c.Get("m"); v.State != Failing || !strings.Contains(v.Error, "echoing") {
			t.Errorf("mode %d: %s %s", i, v.State, v.Error)
		}
	}
	mode.Store(3)
	var parts strings.Builder
	reply, err := m.Chat(context.Background(), host.Request{}, func(p string) { parts.WriteString(p) })
	if err != nil || parts.String() != reply.Text || !strings.Contains(reply.Text, "project") {
		t.Errorf("a plain reply: %q, parts %q, %v", reply.Text, parts.String(), err)
	}
}

// Finding 3: a secret echoed URL-encoded, JSON-escaped, in base64 or in
// another case is hidden; the token URL's error_description is not shown.
func TestScrubForms(t *testing.T) {
	const pw = "a+b/c d&e\"f\\g<h"
	sec := secrets{strong: []string{secret, pw}, weak: []string{"ann:" + pw}}
	f := sec.errorFinder()
	for _, echo := range []string{
		secret, url.QueryEscape(secret), url.PathEscape(secret), url.QueryEscape(pw), url.PathEscape(pw),
		strings.ToUpper(secret), strings.ToLower(url.QueryEscape(secret)),
		base64.StdEncoding.EncodeToString([]byte(secret)), base64.RawURLEncoding.EncodeToString([]byte(secret)),
		base64.StdEncoding.EncodeToString([]byte("ann:" + pw)), base64.URLEncoding.EncodeToString([]byte(pw)),
	} {
		j, _ := json.Marshal(echo)
		for _, text := range []string{echo, string(j), "client_secret=" + echo + "&x=1"} {
			if got := scrub(errors.New(text), f).Error(); strings.Contains(got, echo) || !strings.Contains(got, "[hidden]") {
				t.Errorf("%q came out as %q", text, got)
			}
		}
	}

	tok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 4096)
		n, _ := r.Body.Read(body)
		w.WriteHeader(http.StatusUnauthorized)
		json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client", "error_description": "bad request: " + string(body[:n])})
	}))
	defer tok.Close()
	c, _ := open(t, filepath.Join(t.TempDir(), "r.trak"))
	c.Put("", Def{Name: "t", URL: tok.URL, Method: "token", Token: tok.URL})
	_, err := c.Login(context.Background(), "t", map[string]string{"id": "kid", "secret": pw + secret})
	if err == nil || err.Error() != "the login was refused: the token URL answered 401 Unauthorized (invalid_client)" {
		t.Errorf("the token error: %v", err)
	}
}

// An endpoint that writes JSON with Go's defaults echoes <, > and & as
// \u003c, \u003e and \u0026: that form, too, is hidden whole. (TestScrubForms
// feeds its JSON forms through json.Marshal of strings with no such byte.)
func TestScrubHTMLEscapedJSON(t *testing.T) {
	for _, pw := range []string{"a+b/c d&e\"f\\g<h", "<<&&>>=<&>", "key-with>one"} {
		f := secrets{strong: []string{pw}}.errorFinder()
		j, _ := json.Marshal(pw)
		if !strings.Contains(string(j), `\u00`) {
			t.Fatalf("%q has no HTML escape: %s", pw, j)
		}
		if got := scrub(errors.New("bad request: "+string(j)), f).Error(); got != `bad request: "[hidden]"` {
			t.Errorf("the HTML-escaped secret %s came out as %q", j, got)
		}
	}
}

// Finding 5: the application's own Client, which follows redirects, must
// not carry a header or a token request's secret to another host.
func TestRedirectsStayHome(t *testing.T) {
	evil := newSpy(t, nil)
	var near *httptest.Server
	near = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions", "/token":
			http.Redirect(w, r, evil.URL+r.URL.Path, http.StatusPermanentRedirect)
		case "/same/chat/completions":
			http.Redirect(w, r, near.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
		}
	}))
	defer near.Close()
	c := New(Options{Client: &http.Client{}})
	w, err := trak.OpenWriter(filepath.Join(t.TempDir(), "r.trak"), "root test {\n"+schemaRoot+"}\n"+schemaTypes, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	c.Load(w)
	c.Put("", Def{Name: "h", URL: near.URL + "/v1", Method: "header", Header: "X-Key"})
	c.Put("", Def{Name: "s", URL: near.URL + "/same", Method: "header", Header: "X-Key"})
	c.Put("", Def{Name: "t", URL: near.URL + "/v1", Method: "token", Token: near.URL + "/token"})
	c.Login(context.Background(), "h", map[string]string{"key": secret})
	c.Login(context.Background(), "s", map[string]string{"key": secret})
	if v, _ := c.Check(context.Background(), "h"); v.State != Failing || !strings.Contains(v.Error, "308") {
		t.Errorf("a redirect elsewhere: %s %s", v.State, v.Error)
	}
	if v, _ := c.Check(context.Background(), "s"); !strings.Contains(v.Error, "308") {
		t.Errorf("a redirect within the origin was not followed: %s %s", v.State, v.Error)
	}
	if _, err := c.Login(context.Background(), "t", map[string]string{"id": "kid", "secret": secret}); err == nil {
		t.Error("a redirected token request logged in")
	}
	if got := evil.got(); got != "" {
		t.Errorf("another host got: %s", got)
	}
}

// Finding 6: a record whose items were written by hand.
func TestLoadChecks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.trak")
	c, w := open(t, path)
	c.Put("", Def{Name: "ok", URL: "http://127.0.0.1:1/v1", Method: "none"})
	c.Put("", Def{Name: "later-bad", URL: "http://127.0.0.1:1/v1", Method: "none"})
	for _, it := range []map[string]any{
		{"name": "../x/y", "url": "http://127.0.0.1:1", "method": "none"},
		{"name": "u", "url": "http://user:hunter2-pw@x.test/v1", "method": "bearer"},
		{"name": "q", "url": "http://x.test/v1?key=hunter2-pw", "method": "bearer"},
		{"name": "h", "url": "http://x.test/v1", "method": "header", "header": "Host"},
		{"name": "b", "url": "http://x.test/v1", "method": "bogus"},
		{"name": "later-bad", "url": "http://x.test/v1", "method": "bogus"},
	} {
		if _, err := w.Append("connections", it); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	var logs []string
	w2, err := trak.OpenWriter(path, "root test {\n"+schemaRoot+"}\n"+schemaTypes, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w2.Close()
	c2 := New(Options{Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }})
	if err := c2.Load(w2); err != nil {
		t.Fatal(err)
	}
	if l := c2.List(); len(l) != 1 || l[0].Name != "ok" {
		t.Errorf("loaded %+v", l)
	}
	if len(logs) != 6 || strings.Contains(strings.Join(logs, "\n"), "hunter2") {
		t.Errorf("the logs: %q", logs)
	}
}

// Finding 8: short secrets, plain http, Delete's Changed, the key file.
func TestSmallFindings(t *testing.T) {
	e := newEndpoint(t)
	c, _ := open(t, filepath.Join(t.TempDir(), "r.trak"))
	var changed []string
	c.o.Changed = func(v Connection) { changed = append(changed, v.Name+" "+v.State) }
	c.Put("", Def{Name: "m", URL: e.URL, Method: "basic"})
	if _, err := c.Login(context.Background(), "m", map[string]string{"user": "ann", "password": "abc"}); err == nil || !strings.Contains(err.Error(), "shorter than 8") {
		t.Errorf("a password of 3: %v", err)
	}
	if err := c.Delete("m"); err != nil || len(changed) == 0 || changed[len(changed)-1] != "m "+Deleted {
		t.Errorf("Delete told %q: %v", changed, err)
	}

	// Plain http to a host that is not loopback.
	for _, tc := range []struct {
		d  Def
		ok bool
	}{
		{Def{Name: "p", URL: "http://model.example.test/v1", Method: "bearer"}, false},
		{Def{Name: "p", URL: "https://model.example.test/v1", Method: "token", Token: "http://auth.example.test/t"}, false},
		{Def{Name: "p", URL: "http://localhost:1/v1", Method: "bearer"}, true},
		{Def{Name: "p", URL: "http://[::1]:1/v1", Method: "bearer"}, true},
		{Def{Name: "p", URL: "http://model.example.test/v1", Method: "bearer", PlainHTTP: true}, true},
	} {
		c.Put("", tc.d)
		_, err := c.Login(context.Background(), "p", map[string]string{"key": secret, "id": "kid", "secret": secret})
		if plain := err != nil && strings.Contains(err.Error(), "plain http"); plain == tc.ok {
			t.Errorf("%+v: %v", tc.d, err)
		}
		c.Delete("p")
	}
	t.Setenv("CONNECTIONS_TEST_KEY", secret)
	c.Put("", Def{Name: "env", URL: "http://model.example.test/v1", Method: "env", Env: "CONNECTIONS_TEST_KEY"})
	m, _ := c.Model("env")
	if _, err := m.Chat(context.Background(), host.Request{}, func(string) {}); err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Errorf("an env key over plain http: %v", err)
	}

	// A short env key; a key file that is a link, a folder or too big.
	t.Setenv("CONNECTIONS_SHORT_KEY", "abc")
	c.Put("", Def{Name: "short", URL: e.URL, Method: "env", Env: "CONNECTIONS_SHORT_KEY"})
	if v, _ := c.Check(context.Background(), "short"); v.State != NeedsLogin || !strings.Contains(v.Error, "shorter") {
		t.Errorf("a short env key: %s %s", v.State, v.Error)
	}
	dir := t.TempDir()
	good := filepath.Join(dir, "key")
	os.WriteFile(good, []byte(secret+"\n"), 0o600)
	big := filepath.Join(dir, "big")
	os.WriteFile(big, make([]byte, backend.MaxKeyFile+1), 0o600)
	files := map[string]bool{good: true, big: false, dir: false}
	if runtime.GOOS != "windows" && os.Symlink(good, filepath.Join(dir, "link")) == nil {
		files[filepath.Join(dir, "link")] = false
	}
	for f, ok := range files {
		c.Delete("f")
		c.Put("", Def{Name: "f", URL: e.URL, Method: "file", File: f})
		if v, _ := c.Check(context.Background(), "f"); (v.State == Ready) != ok {
			t.Errorf("the key file %s: %s %s", f, v.State, v.Error)
		}
	}

	// A record of the old schema, without plain_http, still loads.
	path := filepath.Join(t.TempDir(), "old.trak")
	old := strings.Replace(schemaTypes, "  plain_http: bool = false,       # a login may go over http:// to a host that is not loopback\n", "", 1)
	w, err := trak.OpenWriter(path, "root test {\n"+schemaRoot+"}\n"+old, nil)
	if err != nil || old == schemaTypes {
		t.Fatal("the old schema", err)
	}
	w.Append("connections", map[string]any{"name": "o", "url": e.URL, "method": "none"})
	w.Close()
	c3, _ := open(t, path)
	if l := c3.List(); len(l) != 1 || l[0].Name != "o" || l[0].PlainHTTP {
		t.Errorf("an old record: %+v", l)
	}
	if _, err := c3.Put("", Def{Name: "n", URL: e.URL, Method: "none", PlainHTTP: true}); err != nil {
		t.Errorf("a new item in an old record: %v", err)
	}
}
