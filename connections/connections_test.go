package connections

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

const secret = "Q^7~zK|x^Rw~9m|Pv^"

// endpoint is a chat-completions server that answers what status says and
// keeps the last request's headers.
type endpoint struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	got    http.Header
}

func newEndpoint(t *testing.T) *endpoint {
	e := &endpoint{status: 200}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.got = r.Header.Clone()
		status := e.status
		e.mu.Unlock()
		if status != 200 {
			w.WriteHeader(status) // echoes the key's end, as some endpoints do
			w.Write([]byte(`{"error":{"message":"Incorrect API key provided: ...` + secret[len(secret)-4:] + `"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(e.Close)
	return e
}

func (e *endpoint) set(status int) { e.mu.Lock(); e.status = status; e.mu.Unlock() }
func (e *endpoint) header(k string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.got.Get(k)
}

func open(t *testing.T, path string) (*Connections, *trak.Writer) {
	t.Helper()
	w, err := trak.OpenWriter(path, "root test {\n"+schemaRoot+"}\n"+schemaTypes, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	c := New(Options{})
	if err := c.Load(w); err != nil {
		t.Fatal(err)
	}
	return c, w
}

// noPiece fails if text holds the secret or any 4 bytes of it.
func noPiece(t *testing.T, what, text string, secrets ...string) {
	t.Helper()
	for _, s := range append(secrets, secret) {
		for i := 0; i+4 <= len(s); i++ {
			if strings.Contains(text, s[i:i+4]) {
				t.Errorf("%s holds %q of a secret: %s", what, s[i:i+4], text)
				return
			}
		}
	}
}

func TestDefinitions(t *testing.T) {
	for _, tc := range []struct {
		d    Def
		want string // a piece of the error; "" for none
	}{
		{Def{Name: "a", URL: "http://127.0.0.1:1/v1", Method: "none"}, ""},
		{Def{Name: "a", URL: "https://x.test/v1", Method: "header", Header: "x-api-key"}, ""},
		{Def{Name: "a", URL: "https://x.test/v1", Method: "token", Token: "https://x.test/token", Scope: "chat"}, ""},
		{Def{Name: "a", URL: "https://user:pw@x.test/v1", Method: "none"}, "no login"},
		{Def{Name: "a", URL: "https://x.test/v1?key=k", Method: "none"}, "no login"},
		{Def{Name: "a", URL: "ftp://x.test", Method: "none"}, "http://"},
		{Def{Name: "../a", URL: "http://x.test", Method: "none"}, "name"},
		{Def{Name: "a", URL: "http://x.test", Method: "magic"}, "method"},
		{Def{Name: "a", URL: "http://x.test", Method: "header", Header: "Content-Type"}, "header"},
		{Def{Name: "a", URL: "http://x.test", Method: "header", Header: "X-A\r\nB"}, "one line"},
		{Def{Name: "a", URL: "http://x.test", Method: "env", Env: "1A"}, "variable"},
		{Def{Name: "a", URL: "http://x.test", Method: "token", Token: "http://u:p@x.test/t"}, "token URL"},
	} {
		_, err := check(tc.d)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%+v: %v, want %q", tc.d, err, tc.want)
		}
	}
}

// Each method sends what it should, and its state follows.
func TestMethods(t *testing.T) {
	e := newEndpoint(t)
	tok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.PostForm.Get("client_secret") != secret || r.PostForm.Get("scope") != "chat" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":"invalid_client","error_description":"no such key ` + secret[3:9] + `"}`))
			return
		}
		w.Write([]byte(`{"access_token":"tok-` + secret + `","expires_in":"3600"}`))
	}))
	defer tok.Close()
	os.Setenv("CONNECTIONS_TEST_KEY", secret)
	defer os.Unsetenv("CONNECTIONS_TEST_KEY")
	keyFile := filepath.Join(t.TempDir(), "key")
	os.WriteFile(keyFile, []byte(secret+"\n"), 0o600)

	for _, tc := range []struct {
		d       Def
		typed   map[string]string
		header  string // the header sent
		want    string // its value
		loginOK bool
	}{
		{Def{Method: "none"}, nil, "Authorization", "", false},
		{Def{Method: "bearer"}, map[string]string{"key": " " + secret + " "}, "Authorization", "Bearer " + secret, true},
		{Def{Method: "header", Header: "x-api-key"}, map[string]string{"key": secret}, "X-Api-Key", secret, true},
		{Def{Method: "basic"}, map[string]string{"user": "ann", "password": secret}, "Authorization",
			"Basic " + base64.StdEncoding.EncodeToString([]byte("ann:"+secret)), true},
		{Def{Method: "token", Token: tok.URL, Scope: "chat"}, map[string]string{"id": "kid", "secret": secret}, "Authorization", "Bearer tok-" + secret, true},
		{Def{Method: "env", Env: "CONNECTIONS_TEST_KEY"}, nil, "Authorization", "Bearer " + secret, false},
		{Def{Method: "file", File: keyFile}, nil, "Authorization", "Bearer " + secret, false},
	} {
		t.Run(tc.d.Method, func(t *testing.T) {
			c, _ := open(t, filepath.Join(t.TempDir(), "r.trak"))
			tc.d.Name, tc.d.URL = "m", e.URL+"/v1"
			v, err := c.Put("", tc.d)
			if err != nil {
				t.Fatal(err)
			}
			if typed[tc.d.Method] != nil {
				if v.State != NeedsLogin {
					t.Fatalf("before a login: %s", v.State)
				}
				if v, err = c.Login(context.Background(), "m", map[string]string{"user": "ann"}); err == nil {
					t.Fatal("a login without its secret was taken")
				}
				if v, err = c.Login(context.Background(), "m", tc.typed); err != nil {
					t.Fatal(err)
				}
			} else if _, err := c.Login(context.Background(), "m", tc.typed); err == nil {
				t.Error("a typed login was taken for a method without one")
			}
			if v.State != Ready {
				t.Fatalf("state %s %s", v.State, v.Error)
			}
			if v, _ = c.Check(context.Background(), "m"); v.State != Ready || e.header(tc.header) != tc.want {
				t.Fatalf("check: %s %s; sent %q", v.State, v.Error, e.header(tc.header))
			}
			if tc.d.Method == "token" && (v.Expires < time.Now().Add(59*time.Minute).UnixMilli()) {
				t.Errorf("expires %d", v.Expires)
			}
			if tc.d.Method == "none" {
				return
			}
			e.set(429)
			defer e.set(200)
			if v, _ = c.Check(context.Background(), "m"); v.State != Failing {
				t.Errorf("429: %s", v.State)
			}
			noPiece(t, "the 429 error", v.Error)
			e.set(401)
			if v, _ = c.Check(context.Background(), "m"); v.State != NeedsLogin || !strings.Contains(v.Error, "401") {
				t.Errorf("401: %s %s", v.State, v.Error)
			}
			noPiece(t, "the 401 error", v.Error)
			e.set(200)
			if v, _ = c.Check(context.Background(), "m"); tc.loginOK && v.State != NeedsLogin {
				t.Errorf("a refused login was kept: %s", v.State)
			}
		})
	}
	// A refused token request names no piece of what was typed.
	c, _ := open(t, filepath.Join(t.TempDir(), "r.trak"))
	c.Put("", Def{Name: "t", URL: e.URL, Method: "token", Token: tok.URL, Scope: "other"})
	_, err := c.Login(context.Background(), "t", map[string]string{"id": "kid", "secret": secret})
	if err == nil || !strings.Contains(err.Error(), "invalid_client") {
		t.Fatalf("refused token: %v", err)
	}
	noPiece(t, "the token error", err.Error())
}

// Definitions outlive a restart, logins don't; a change of where a login
// goes forgets it; an expired token needs a login.
func TestRecordAndLifecycle(t *testing.T) {
	e := newEndpoint(t)
	path := filepath.Join(t.TempDir(), "r.trak")
	var changed []string
	c, w := open(t, path)
	c.o.Changed = func(v Connection) { changed = append(changed, v.Name+" "+v.State) }
	must := func(v Connection, err error) Connection {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	must(c.Put("", Def{Name: "a", URL: e.URL, Model: "m1", Method: "bearer"}))
	must(c.Put("", Def{Name: "b", URL: e.URL, Method: "none"}))
	if _, err := c.Put("", Def{Name: "a", URL: e.URL, Method: "none"}); err == nil {
		t.Error("a second connection a was added")
	}
	must(c.Login(context.Background(), "a", map[string]string{"key": secret}))
	if v := must(c.Put("a", Def{Name: "a2", URL: e.URL, Model: "m2", Method: "bearer"})); v.State != Ready {
		t.Errorf("a rename and a new model forgot the login: %s", v.State)
	}
	if v := must(c.Put("a2", Def{Name: "a2", URL: e.URL + "/other", Method: "bearer"})); v.State != NeedsLogin {
		t.Errorf("a new URL kept the login: %s", v.State)
	}
	must(c.Login(context.Background(), "a2", map[string]string{"key": secret}))
	if v := must(c.Logout("a2")); v.State != NeedsLogin {
		t.Errorf("logout: %s", v.State)
	}
	if err := c.Delete("b"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Model("b"); err == nil {
		t.Error("a deleted connection gave a model")
	}
	must(c.Login(context.Background(), "a2", map[string]string{"key": secret}))
	c.mu.Lock()
	c.m["a2"].cred.expires = time.Now().Add(-time.Second)
	c.mu.Unlock()
	if v := must(c.Get("a2")); v.State != NeedsLogin || v.Error != "the token has expired" {
		t.Errorf("expired: %s %s", v.State, v.Error)
	}
	m, _ := c.Model("a2")
	if _, err := m.Chat(context.Background(), host.Request{}, func(string) {}); !errors.As(err, new(*backend.LoginError)) {
		t.Errorf("an expired token was sent: %v", err)
	}
	if strings.Join(changed, ",") == "" {
		t.Error("Changed was never told")
	}

	w.Close()
	b, _ := os.ReadFile(path)
	noPiece(t, "the record", string(b))
	c2, _ := open(t, path)
	list := c2.List()
	if len(list) != 1 || list[0].Name != "a2" || list[0].URL != e.URL+"/other" || list[0].State != NeedsLogin {
		t.Errorf("after a restart: %+v", list)
	}
}

func TestScrub(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"key sk-" + secret + " refused", "key sk-[hidden] refused"},
		{"ends ..." + secret[len(secret)-4:], "ends ...[hidden]"},
		{"nothing here", "nothing here"},
	} {
		if got := scrub(errors.New(tc.in), secrets{strong: []string{secret}}.errorFinder()).Error(); got != tc.want {
			t.Errorf("%q: %q", tc.in, got)
		}
	}
	var l *backend.LoginError
	if err := scrub(&backend.LoginError{Msg: secret}, secrets{strong: []string{secret}}.errorFinder()); !errors.As(err, &l) || l.Msg != "[hidden]" {
		t.Errorf("a LoginError: %v", err)
	}
	if err := scrub(backend.ErrSilent, secrets{}.errorFinder()); err != backend.ErrSilent {
		t.Error("an error with nothing to hide was changed")
	}
}

func TestHandler(t *testing.T) {
	e := newEndpoint(t)
	c, _ := open(t, filepath.Join(t.TempDir(), "r.trak"))
	h := c.Handler()
	do := func(method, path, body string, xb bool) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if xb {
			r.Header.Set("X-Bittle", "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	def, _ := json.Marshal(Def{Name: "a", URL: e.URL, Method: "bearer"})
	for _, tc := range []struct {
		method, path, body string
		xb                 bool
		code               int
		has                string
	}{
		{"POST", "/connections", string(def), false, 403, "X-Bittle"},
		{"POST", "/connections", string(def), true, 201, `"needs login"`},
		{"POST", "/connections", `{"name":"b"`, true, 400, "JSON"},
		{"GET", "/connections/a/login?key=" + secret, "", false, 405, ""},
		{"POST", "/connections/a/login", `{"key":"` + secret + `"}`, true, 200, `"ready"`},
		{"GET", "/connections", "", false, 200, `"total":1`},
		{"GET", "/connections?q=nothing", "", false, 200, `"total":0`},
		{"POST", "/connections/a/check", "", true, 200, `"ready"`},
		{"POST", "/connections/a/logout", "", true, 200, `"needs login"`},
		{"POST", "/connections/zz/logout", "", true, 404, "no connection"},
		{"POST", "/connections/a", `{"name":"a","url":"http://x.test","method":"none"}`, true, 200, `"ready"`},
		{"POST", "/connections/a/delete", "", true, 200, "deleted"},
		{"GET", "/connections/a", "", false, 404, "no connection"},
	} {
		code, body := do(tc.method, tc.path, tc.body, tc.xb)
		if code != tc.code || !strings.Contains(body, tc.has) {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, code, body)
		}
		noPiece(t, "an answer", body)
	}
}
