package guard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const tok = "s3cret"

func serve(t *testing.T, method, target string, h map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	g, err := New(Options{Token: tok, Addr: "127.0.0.1:7717", Frames: func() []string {
		return []string{"http://a.localhost:9001", "http://b.localhost:9002; script-src *", "http://c.localhost/x"}
	}})
	if err != nil {
		t.Fatal(err)
	}
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	r := httptest.NewRequest(method, target, nil)
	r.Host = "127.0.0.1:7717"
	for k, v := range h {
		if k == "Host" {
			r.Host = v
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	g.Wrap(next).ServeHTTP(w, r)
	return w
}

func TestGuard(t *testing.T) {
	const passed = http.StatusTeapot
	cookie := "bittle_7717=" + tok
	own := "http://127.0.0.1:7717"
	cases := []struct {
		name, method, target string
		h                    map[string]string
		want                 int
	}{
		{"loopback without token", "GET", "/", nil, 401},
		{"cookie", "GET", "/", map[string]string{"Cookie": cookie}, passed},
		{"cookie of another port", "GET", "/", map[string]string{"Cookie": "bittle_8000=" + tok}, 401},
		{"wrong cookie", "GET", "/", map[string]string{"Cookie": "bittle_7717=s3cre"}, 401},
		{"bearer", "POST", "/api", map[string]string{"Authorization": "Bearer " + tok}, passed},
		{"wrong bearer", "GET", "/", map[string]string{"Authorization": "Bearer s3cretX", "Cookie": cookie}, 401},
		{"token in query off the login path", "GET", "/api?token=" + tok, nil, 401},
		{"localhost name", "GET", "/", map[string]string{"Host": "localhost:7717", "Cookie": cookie}, passed},
		{"IPv6 loopback", "GET", "/", map[string]string{"Host": "[::1]:7717", "Cookie": cookie}, passed},
		{"foreign name pointed here", "GET", "/", map[string]string{"Host": "evil.example:7717", "Cookie": cookie}, 403},
		{"other port", "GET", "/", map[string]string{"Host": "127.0.0.1:8000", "Cookie": cookie}, 403},
		{"own origin POST", "POST", "/api", map[string]string{"Origin": own, "Cookie": cookie}, passed},
		{"POST without origin, cookie only", "POST", "/api", map[string]string{"Cookie": cookie}, 403},
		{"foreign origin POST", "POST", "/api", map[string]string{"Origin": "http://evil.example", "Cookie": cookie}, 403},
		{"foreign origin with bearer", "POST", "/api", map[string]string{"Origin": "http://evil.example", "Authorization": "Bearer " + tok}, 403},
		{"opaque origin", "POST", "/api", map[string]string{"Origin": "null", "Cookie": cookie}, 403},
		{"other port is another origin", "POST", "/api", map[string]string{"Origin": "http://127.0.0.1:8000", "Cookie": cookie}, 403},
		{"websocket without origin", "GET", "/ws", map[string]string{"Upgrade": "websocket", "Cookie": cookie}, 403},
		{"websocket, own origin", "GET", "/ws", map[string]string{"Upgrade": "websocket", "Origin": own, "Cookie": cookie}, passed},
		{"cross-site read", "GET", "/", map[string]string{"Sec-Fetch-Site": "cross-site", "Cookie": cookie}, 403},
		{"same-site (a tunnel's page)", "GET", "/", map[string]string{"Sec-Fetch-Site": "same-site", "Cookie": cookie}, 403},
		{"same-origin", "GET", "/", map[string]string{"Sec-Fetch-Site": "same-origin", "Cookie": cookie}, passed},
		{"login, wrong token", "GET", LoginPath + "?token=nope", nil, 401},
		{"login, wrong host", "GET", LoginPath + "?token=" + tok, map[string]string{"Host": "evil.example:7717"}, 403},
		{"login from a link on another site", "GET", LoginPath + "?token=" + tok, map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if w := serve(t, c.method, c.target, c.h); w.Code != c.want {
				t.Fatalf("got %d, want %d", w.Code, c.want)
			}
		})
	}
}

func TestLogin(t *testing.T) {
	w := serve(t, "GET", LoginPath+"?token="+tok, map[string]string{"Sec-Fetch-Site": "none"})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("got %d to %q, want 303 to /", w.Code, w.Header().Get("Location"))
	}
	c := w.Result().Cookies()
	if len(c) != 1 || c[0].Value != tok || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode || c[0].Domain != "" {
		t.Fatalf("cookie %+v: want host-only, HttpOnly, Strict, with the token", c)
	}
}

func TestHeaders(t *testing.T) {
	for _, w := range []*httptest.ResponseRecorder{serve(t, "GET", "/", nil), serve(t, "GET", "/", map[string]string{"Cookie": "bittle_7717=" + tok})} {
		for k, v := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer"} {
			if got := w.Header().Get(k); got != v {
				t.Errorf("%s = %q, want %q", k, got, v)
			}
		}
		csp := w.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "frame-ancestors 'none'", "frame-src http://a.localhost:9001;", "object-src 'none'", "base-uri 'none'", "form-action 'self'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("CSP %q lacks %q", csp, want)
			}
		}
		if strings.Contains(csp, "b.localhost") || strings.Contains(csp, "c.localhost") {
			t.Errorf("CSP %q lets a bad origin in", csp)
		}
	}
}

func TestNewTokenAndFile(t *testing.T) {
	a, _ := New(Options{Addr: "127.0.0.1:7717"})
	b, _ := New(Options{Addr: "127.0.0.1:7717"})
	if len(a.token) != 32 || a.token == b.token {
		t.Fatalf("tokens %q and %q: want 32 hex characters, different each time", a.token, b.token)
	}
	if !strings.HasSuffix(a.URL(), LoginPath+"?token="+a.token) {
		t.Errorf("URL %q", a.URL())
	}
	if _, err := New(Options{Addr: "7717"}); err == nil {
		t.Error("an address without a port was taken")
	}
	path := filepath.Join(t.TempDir(), "dir", "token")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte("old"), 0o644)
	if err := a.TokenFile(path); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	addr, token, err := ReadTokenFile(path)
	if err != nil || addr != "127.0.0.1:7717" || token != a.token {
		t.Errorf("read back %q %q %v", addr, token, err)
	}
}
