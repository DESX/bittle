package guard

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const tok = "s3cretS3cretS3cretS3cret"

// passed is what the guarded handler answers, so any request that got
// through shows.
const passed = http.StatusTeapot

func newGuard(t testing.TB, addr string) *Guard {
	t.Helper()
	g, err := New(Options{Token: tok, Addr: addr, Frames: func() []string {
		return []string{"http://a.localhost:9001", "http://b.localhost:9002; script-src *", "http://c.localhost/x", "http://*", "http://*.localhost:1", "https://"}
	}})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func do(g *Guard, method, target string, h map[string]string) *httptest.ResponseRecorder {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(passed) })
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

func code(link string) string {
	u, _ := url.Parse(link)
	return u.Query().Get("code")
}

func TestGuard(t *testing.T) {
	g := newGuard(t, "127.0.0.1:7717")
	cookie := "bittle_7717=" + tok
	own := "http://127.0.0.1:7717"
	bearer := "Bearer " + tok
	cases := []struct {
		name, method, target string
		h                    map[string]string
		want                 int
	}{
		{"loopback without token", "GET", "/", nil, 401},
		{"cookie", "GET", "/", map[string]string{"Cookie": cookie}, passed},
		{"cookie of another port", "GET", "/", map[string]string{"Cookie": "bittle_8000=" + tok}, 401},
		{"wrong cookie", "GET", "/", map[string]string{"Cookie": "bittle_7717=s3cre"}, 401},
		{"a planted cookie first, then the real one", "GET", "/", map[string]string{"Cookie": "bittle_7717=junk; " + cookie}, passed},
		{"bearer", "POST", "/api", map[string]string{"Authorization": bearer}, passed},
		{"wrong bearer, even with a good cookie", "GET", "/", map[string]string{"Authorization": "Bearer s3cretX", "Cookie": cookie}, 401},
		{"token in a query", "GET", "/api?token=" + tok, nil, 401},
		{"token as a login code", "GET", LoginPath + "?code=" + tok, nil, 401},
		{"HEAD without token", "HEAD", "/", nil, 401},
		{"OPTIONS from a foreign origin", "OPTIONS", "/api", map[string]string{"Origin": "http://evil.example", "Cookie": cookie}, 403},
		{"OPTIONS without origin, cookie only", "OPTIONS", "/api", map[string]string{"Cookie": cookie}, 403},
		{"localhost name", "GET", "/", map[string]string{"Host": "localhost:7717", "Cookie": cookie}, passed},
		{"uppercase name", "GET", "/", map[string]string{"Host": "LOCALHOST:7717", "Cookie": cookie}, passed},
		{"IPv6 loopback", "GET", "/", map[string]string{"Host": "[::1]:7717", "Cookie": cookie}, passed},
		{"name with a trailing dot", "GET", "/", map[string]string{"Host": "localhost.:7717", "Cookie": cookie}, 403},
		{"name without a port", "GET", "/", map[string]string{"Host": "127.0.0.1", "Cookie": cookie}, 403},
		{"empty name", "GET", "/", map[string]string{"Host": "", "Cookie": cookie}, 403},
		{"foreign name pointed here", "GET", "/", map[string]string{"Host": "evil.example:7717", "Cookie": cookie}, 403},
		{"other port", "GET", "/", map[string]string{"Host": "127.0.0.1:8000", "Cookie": cookie}, 403},
		{"own origin POST", "POST", "/api", map[string]string{"Origin": own, "Cookie": cookie}, passed},
		{"POST without origin, cookie only", "POST", "/api", map[string]string{"Cookie": cookie}, 403},
		{"foreign origin POST", "POST", "/api", map[string]string{"Origin": "http://evil.example", "Cookie": cookie}, 403},
		{"foreign origin with bearer", "POST", "/api", map[string]string{"Origin": "http://evil.example", "Authorization": bearer}, 403},
		{"opaque origin", "POST", "/api", map[string]string{"Origin": "null", "Cookie": cookie}, 403},
		{"other port is another origin", "POST", "/api", map[string]string{"Origin": "http://127.0.0.1:8000", "Cookie": cookie}, 403},
		{"websocket without origin", "GET", "/ws", map[string]string{"Upgrade": "websocket", "Cookie": cookie}, 403},
		{"websocket, own origin", "GET", "/ws", map[string]string{"Upgrade": "websocket", "Origin": own, "Cookie": cookie}, passed},
		{"cross-site read", "GET", "/", map[string]string{"Sec-Fetch-Site": "cross-site", "Cookie": cookie}, 403},
		{"same-site (a tunnel's page)", "GET", "/", map[string]string{"Sec-Fetch-Site": "same-site", "Cookie": cookie}, 403},
		{"same-site navigation off the login path", "GET", "/", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Cookie": cookie}, 403},
		{"same-origin", "GET", "/", map[string]string{"Sec-Fetch-Site": "same-origin", "Cookie": cookie}, passed},
		{"login, wrong code", "GET", LoginPath + "?code=nope", nil, 401},
		{"login, no code", "GET", LoginPath, nil, 401},
		{"login by POST", "POST", LoginPath + "?code=nope", map[string]string{"Origin": own}, 401},
		{"login, a fetch from another site", "GET", LoginPath + "?code=" + code(g.URL()), map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "cors"}, 403},
		{"login, wrong host", "GET", LoginPath + "?code=" + code(g.URL()), map[string]string{"Host": "evil.example:7717"}, 403},
		{"new link with the bearer", "POST", LinkPath, map[string]string{"Authorization": bearer}, 200},
		{"new link with the cookie only", "POST", LinkPath, map[string]string{"Origin": own, "Cookie": cookie}, 405},
		{"new link by GET", "GET", LinkPath, map[string]string{"Authorization": bearer}, 405},
		{"new link without token", "POST", LinkPath, nil, 403},
		{"new link, own origin, no token", "POST", LinkPath, map[string]string{"Origin": own}, 401},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if w := do(g, c.method, c.target, c.h); w.Code != c.want {
				t.Fatalf("got %d, want %d", w.Code, c.want)
			}
		})
	}
}

func TestLogin(t *testing.T) {
	g := newGuard(t, "127.0.0.1:7717")
	link := g.URL()
	if !strings.HasPrefix(link, "http://127.0.0.1:7717"+LoginPath+"?code=") || strings.Contains(link, tok) {
		t.Fatalf("link %q: want a code, never the token", link)
	}
	// Followed from a page elsewhere, as a navigation: let in.
	w := do(g, "GET", LoginPath+"?code="+code(link), map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"})
	// A page that goes on to "/" by itself, so that request is same-origin.
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `<meta http-equiv="refresh" content="0;url=/">`) {
		t.Fatalf("got %d %q, want a page that goes on to /", w.Code, w.Body.String())
	}
	c := w.Result().Cookies()
	if len(c) != 1 || c[0].Value != tok || !c[0].HttpOnly || c[0].SameSite != http.SameSiteStrictMode || c[0].Domain != "" || c[0].Path != "/" {
		t.Fatalf("cookie %+v: want host-only, HttpOnly, Strict, with the token", c)
	}
	if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Error("the login answer lacks guard's headers")
	}
	// A link works once.
	if w := do(g, "GET", LoginPath+"?code="+code(link), nil); w.Code != 401 {
		t.Fatalf("a used link: got %d, want 401", w.Code)
	}
	// Links are independent, and a new one comes from LinkPath.
	a, b := g.URL(), g.URL()
	if a == b {
		t.Fatal("two links alike")
	}
	w = do(g, "POST", LinkPath, map[string]string{"Authorization": "Bearer " + tok})
	fresh := strings.TrimSpace(w.Body.String())
	if w.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(fresh, "http://127.0.0.1:7717"+LoginPath+"?code=") {
		t.Fatalf("LinkPath: %q, headers %v", fresh, w.Header())
	}
	// A POST to the login path does not spend a good code.
	keep := g.URL()
	if w := do(g, "POST", LoginPath+"?code="+code(keep), map[string]string{"Origin": "http://127.0.0.1:7717"}); w.Code != 401 {
		t.Fatalf("POST to the login path: %d", w.Code)
	}
	if w := do(g, "GET", LoginPath+"?code="+code(keep), nil); w.Code != http.StatusOK {
		t.Fatalf("the code after a POST: %d, want still good", w.Code)
	}
	for _, l := range []string{b, a, fresh} {
		if w := do(g, "GET", LoginPath+"?code="+code(l), nil); w.Code != http.StatusOK {
			t.Fatalf("link %q: got %d", l, w.Code)
		}
	}
}

func TestOneUse(t *testing.T) {
	g := newGuard(t, "127.0.0.1:7717")
	for round := 0; round < 20; round++ {
		c := code(g.URL())
		won := make(chan bool, 16)
		for i := 0; i < 16; i++ {
			go func() { won <- do(g, "GET", LoginPath+"?code="+c, nil).Code == http.StatusOK }()
		}
		n := 0
		for i := 0; i < 16; i++ {
			if <-won {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("one code let in %d of 16 at once", n)
		}
	}
}

func TestLinksEnd(t *testing.T) {
	g := newGuard(t, "127.0.0.1:7717")
	old := g.URL()
	g.mu.Lock()
	g.links[code(old)] = time.Now().Add(-time.Second)
	g.mu.Unlock()
	if w := do(g, "GET", LoginPath+"?code="+code(old), nil); w.Code != 401 {
		t.Fatalf("an old link: got %d, want 401", w.Code)
	}
	// The oldest goes first, even when all end at the same moment.
	first := g.URL()
	second := g.URL()
	g.mu.Lock()
	for c := range g.links {
		g.links[c] = time.Now().Add(time.Hour)
	}
	g.mu.Unlock()
	for i := 0; i < maxLinks-1; i++ {
		g.URL()
	}
	if w := do(g, "GET", LoginPath+"?code="+code(second), nil); w.Code != http.StatusOK {
		t.Fatalf("the second link: got %d, want still good", w.Code)
	}
	if len(g.links) > maxLinks {
		t.Fatalf("%d links kept", len(g.links))
	}
	if w := do(g, "GET", LoginPath+"?code="+code(first), nil); w.Code != 401 {
		t.Fatalf("the oldest of too many links: got %d, want 401", w.Code)
	}
}

func TestHeaders(t *testing.T) {
	g := newGuard(t, "127.0.0.1:7717")
	for _, w := range []*httptest.ResponseRecorder{do(g, "GET", "/", nil), do(g, "GET", "/", map[string]string{"Host": "evil.example"}), do(g, "GET", "/", map[string]string{"Cookie": "bittle_7717=" + tok})} {
		for k, v := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer",
			"Cross-Origin-Opener-Policy": "same-origin", "Cross-Origin-Resource-Policy": "same-origin", "Cache-Control": "no-store"} {
			if got := w.Header().Get(k); got != v {
				t.Errorf("%d answer: %s = %q, want %q", w.Code, k, got, v)
			}
		}
		csp := w.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'self'", "frame-ancestors 'none'", "frame-src http://a.localhost:9001;", "object-src 'none'", "base-uri 'none'", "form-action 'self'"} {
			if !strings.Contains(csp, want) {
				t.Errorf("CSP %q lacks %q", csp, want)
			}
		}
		for _, bad := range []string{"b.localhost", "c.localhost", "*", "https://;"} {
			if strings.Contains(csp, bad) {
				t.Errorf("CSP %q lets %q in", csp, bad)
			}
		}
	}
	none, _ := New(Options{Token: tok, Addr: "127.0.0.1:7717", CSP: "frame-src *; style-src 'self' 'unsafe-inline'"})
	csp := do(none, "GET", "/", nil).Header().Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "default-src 'self'; frame-ancestors 'none'; frame-src 'none';") || !strings.HasSuffix(csp, "style-src 'self' 'unsafe-inline'") {
		t.Errorf("CSP %q: guard's own directives must come first, the application's after", csp)
	}
}

func TestOptions(t *testing.T) {
	for _, o := range []Options{{Addr: "7717"}, {Addr: ":7717"}, {Addr: "127.0.0.1:"}, {Addr: "127.0.0.1:http"}, {Addr: "127.0.0.1:080"},
		{Addr: "127.0.0.1:99999"}, {Addr: "0.0.0.0:7717"}, {Addr: "[::]:7717"}, {Addr: "127.0.0.1:7717;x"}, {Addr: "a b:7717"}, {Addr: "127.0.0.1:7717", Token: "short1"},
		{Addr: "127.0.0.1:7717", Token: "s3cretS3cretS3cretS3cr;t"}, {Addr: "127.0.0.1:7717", Token: "s3cret s3cretS3cretS3cret"}} {
		if _, err := New(o); err == nil {
			t.Errorf("%+v was taken", o)
		}
	}
	a, _ := New(Options{Addr: "127.0.0.1:7717"})
	b, _ := New(Options{Addr: "127.0.0.1:7717"})
	if len(a.token) != 32 || a.token == b.token {
		t.Fatalf("tokens %q and %q: want 32 hex characters, different each time", a.token, b.token)
	}
	// Port 80: the browser sends the name alone.
	g := newGuard(t, "127.0.0.1:80")
	for _, h := range []string{"127.0.0.1", "localhost", "[::1]", "127.0.0.1:80"} {
		if w := do(g, "GET", "/", map[string]string{"Host": h, "Cookie": "bittle_80=" + tok}); w.Code != passed {
			t.Errorf("port 80, Host %q: got %d", h, w.Code)
		}
	}
	// A name of the application's own, beyond loopback.
	g = newGuard(t, "192.0.2.7:7717")
	if w := do(g, "GET", "/", map[string]string{"Host": "192.0.2.7:7717", "Cookie": "bittle_7717=" + tok}); w.Code != passed {
		t.Errorf("own address: got %d", w.Code)
	}
}

func TestTokenFile(t *testing.T) {
	g := newGuard(t, "127.0.0.1:7717")
	dir := t.TempDir()
	path := filepath.Join(dir, "dir", "token")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte("old"), 0o644)
	if err := g.TokenFile(path); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	addr, token, err := ReadTokenFile(path)
	if err != nil || addr != "127.0.0.1:7717" || token != tok {
		t.Errorf("read back %q %q %v", addr, token, err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	// A link at the path is replaced, never written through.
	target := filepath.Join(dir, "elsewhere")
	os.WriteFile(target, []byte("keep"), 0o600)
	link := filepath.Join(dir, "linked")
	os.Symlink(target, link)
	if err := g.TokenFile(link); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Error("TokenFile wrote through a link")
	}
	// A file others may read, or a link, is refused.
	os.Chmod(path, 0o644)
	if _, _, err := ReadTokenFile(path); err == nil {
		t.Error("a file others may read was taken")
	}
	os.Remove(link)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadTokenFile(link); err == nil {
		t.Error("a link was taken")
	}
	// A folder anyone may write in is refused: they could swap the file.
	open := filepath.Join(dir, "open")
	if err := os.Mkdir(open, 0o777); err != nil {
		t.Fatal(err)
	}
	os.Chmod(open, 0o777)
	if err := g.TokenFile(filepath.Join(open, "token")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadTokenFile(filepath.Join(open, "token")); err == nil {
		t.Error("a file in a folder others may write was taken")
	}
}

// FuzzWrap checks that no Host, Origin, cookie or path lets a request without
// the token through.
func FuzzWrap(f *testing.F) {
	for _, s := range [][4]string{{"127.0.0.1:7717", "", "", "/"}, {"[::1]:7717", "http://[::1]:7717", "bittle_7717=x", "/_bittle/login?code=x"},
		{"LOCALHOST:7717", "null", "bittle_7717=" + tok[:10], "/_bittle/link"}} {
		f.Add(s[0], s[1], s[2], s[3])
	}
	g := newGuard(f, "127.0.0.1:7717")
	for i := 0; i < 10; i++ {
		g.URL() // live codes the fuzzer does not know
	}
	f.Fuzz(func(t *testing.T, host, origin, cookie, path string) {
		if strings.Contains(cookie, tok) || strings.Contains(origin, tok) || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \r\n\t") {
			return
		}
		for _, m := range []string{"GET", "POST"} {
			r, err := http.NewRequest(m, "http://x"+path, nil)
			if err != nil {
				return
			}
			r.Host = host
			r.Header.Set("Origin", origin)
			r.Header.Set("Cookie", cookie)
			r.Header.Set("Authorization", "Bearer "+origin) // not the token: checked above
			r.Header.Set("Sec-Fetch-Site", cookie)
			r.Header.Set("Sec-Fetch-Mode", "navigate")
			w := httptest.NewRecorder()
			g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(passed) })).ServeHTTP(w, r)
			if w.Code == passed || w.Code == http.StatusSeeOther || w.Code == http.StatusOK {
				t.Fatalf("%s %q Host %q Origin %q Cookie %q got through: %d", m, path, host, origin, cookie, w.Code)
			}
		}
	})
}

func TestFileKeepsToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	a, err := New(Options{Addr: "127.0.0.1:7717", File: path})
	if err != nil {
		t.Fatal(err)
	}
	// After a restart, even on another port, the token is the same.
	b, err := New(Options{Addr: "127.0.0.1:7718", File: path})
	if err != nil || b.token != a.token {
		t.Fatalf("token %q after a restart, want %q (%v)", b.token, a.token, err)
	}
	if addr, _, _ := ReadTokenFile(path); addr != "127.0.0.1:7718" {
		t.Errorf("the file names %q, want the new address", addr)
	}
	// A given token wins and is written down.
	c, _ := New(Options{Token: tok, Addr: "127.0.0.1:7717", File: path})
	if _, got, _ := ReadTokenFile(path); c.token != tok || got != tok {
		t.Errorf("given token: %q, file %q", c.token, got)
	}
	// A file that is not private, or holds no good token, gives a new one.
	if runtime.GOOS != "windows" {
		os.Chmod(path, 0o644)
		if d, _ := New(Options{Addr: "127.0.0.1:7717", File: path}); d.token == tok {
			t.Error("the token of a file others may read was used")
		}
	}
	os.WriteFile(path, []byte("127.0.0.1:7717\nshort\n"), 0o600)
	if e, _ := New(Options{Addr: "127.0.0.1:7717", File: path}); len(e.token) != 32 {
		t.Errorf("a bad token in the file was used: %q", e.token)
	}
	if _, err := New(Options{Addr: "127.0.0.1:7717", File: filepath.Join(path, "under-a-file")}); err == nil {
		t.Error("a token file that can't be written was taken")
	}
}
