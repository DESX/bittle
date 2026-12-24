// Package guard decides who may reach an application's HTTP: the person, and
// only through the application's own host name and origin.
//
// The person proves it with the token: in a cookie, which the browser gets by
// opening a one-time login link, or as a bearer token, which the cli reads from
// the token file. A token is needed on loopback too, since the agent's own
// programs can reach loopback. Guard also refuses foreign Host names (DNS
// rebinding), foreign or missing origins on writes, and cross-site requests,
// and it sets the security headers on every answer, refusals included.
//
// Guard logs nothing, so neither the token nor a query string is written down.
// What it does not protect against is in docs/SECURITY.md.
package guard

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// LoginPath takes a one-time code from a login link, sets the cookie and
	// sends the browser on to "/", so the code leaves the address bar.
	LoginPath = "/_bittle/login"
	// LinkPath answers a POST that carries the bearer token with a new login
	// link, so a cli can let the person into a browser again.
	LinkPath = "/_bittle/link"
	// LinkLife is how long an unused login link stays good.
	LinkLife = 24 * time.Hour
	maxLinks = 64 // unused links kept; the oldest goes first
)

type Options struct {
	Token  string          // empty: File's, else a new random 128-bit token; else at least 22 letters and digits
	File   string          // if set, the token file: its token is used again, and New writes it
	Addr   string          // host:port as the browser reaches it, such as 127.0.0.1:7717
	Frames func() []string // origins a page may frame, usually tunnel's list; nil: none
	CSP    string          // more CSP directives, appended; they can't loosen guard's own
}

type Guard struct {
	token, addr, cookie, csp string
	hosts                    map[string]bool
	frames                   func() []string

	mu    sync.Mutex
	links map[string]time.Time // one-time login codes and when they end
	order []string             // the codes in the order they were made
}

func New(o Options) (*Guard, error) {
	host, port, err := net.SplitHostPort(o.Addr)
	if err != nil || !goodHost(host) || !goodPort(port) {
		return nil, fmt.Errorf("guard: address %q: want the host and port a browser uses, such as 127.0.0.1:7717", o.Addr)
	}
	if o.Token == "" && o.File != "" {
		// The same token after a restart, so open pages and the cli go on.
		if _, t, err := ReadTokenFile(o.File); err == nil && valid(t) {
			o.Token = t
		}
	}
	if o.Token == "" {
		o.Token = random()
	} else if !valid(o.Token) {
		return nil, errors.New("guard: a token needs at least 22 letters and digits")
	}
	// Cookies are not kept apart by port, so the name carries it.
	g := &Guard{token: o.Token, addr: o.Addr, cookie: "bittle_" + port, csp: o.CSP, frames: o.Frames,
		hosts: map[string]bool{}, links: map[string]time.Time{}}
	if o.File != "" {
		if err := g.TokenFile(o.File); err != nil {
			return nil, fmt.Errorf("guard: token file: %w", err)
		}
	}
	for _, h := range []string{host, "localhost", "127.0.0.1", "::1"} {
		g.hosts[strings.ToLower(net.JoinHostPort(h, port))] = true
		if port == "80" { // a browser leaves out the default port
			bare := h
			if strings.Contains(h, ":") {
				bare = "[" + h + "]"
			}
			g.hosts[strings.ToLower(bare)] = true
		}
	}
	return g, nil
}

// goodHost is a name or address a browser can be sent to: not a wildcard.
func goodHost(h string) bool {
	if ip := net.ParseIP(h); ip != nil {
		return !ip.IsUnspecified()
	}
	return h != "" && strings.Trim(strings.ToLower(h), "abcdefghijklmnopqrstuvwxyz0123456789.-") == ""
}

func goodPort(p string) bool {
	n, err := strconv.Atoi(p)
	return err == nil && n > 0 && n < 65536 && p == strconv.Itoa(n)
}

func valid(t string) bool {
	return len(t) >= 22 && strings.Trim(t, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == ""
}

func random() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported systems
	}
	return hex.EncodeToString(b)
}

// URL is a new login link for the person, to print or to open in a browser.
// It works once, within LinkLife, so a copy left in a browser's history is
// worth nothing.
func (g *Guard) URL() string {
	code := random()
	now := time.Now().Round(0) // wall clock: a suspended machine's sleep counts
	g.mu.Lock()
	kept := g.order[:0]
	for _, c := range g.order {
		if end, ok := g.links[c]; ok && now.Before(end) {
			kept = append(kept, c)
		} else {
			delete(g.links, c)
		}
	}
	g.order = kept
	for len(g.order) >= maxLinks {
		delete(g.links, g.order[0])
		g.order = g.order[1:]
	}
	g.links[code] = now.Add(LinkLife)
	g.order = append(g.order, code)
	g.mu.Unlock()
	return "http://" + g.addr + LoginPath + "?code=" + code
}

// use spends a login code; it is true if the code was good.
func (g *Guard) use(code string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	end, ok := g.links[code]
	delete(g.links, code) // its place in order goes at the next URL
	return ok && code != "" && time.Now().Round(0).Before(end)
}

func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.headers(w.Header())
		// A foreign name pointed at loopback (DNS rebinding) is refused.
		if !g.hosts[strings.ToLower(r.Host)] {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		login := r.URL.Path == LoginPath && r.Method == http.MethodGet
		// Same-site is refused too: a tunnel's page on a.localhost is same-site.
		// Only the login link may be followed from elsewhere, as a navigation.
		if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" && s != "none" &&
			!(login && r.Header.Get("Sec-Fetch-Mode") == "navigate") {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		b, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if bearer && !g.match(b) {
			http.Error(w, "wrong token", http.StatusUnauthorized)
			return
		}
		// A write or a websocket needs the exact own origin; only the cli,
		// with its bearer token, may send none.
		o := r.Header.Get("Origin")
		write := (r.Method != http.MethodGet && r.Method != http.MethodHead) || r.Header.Get("Upgrade") != ""
		if o != "" && !strings.EqualFold(o, "http://"+r.Host) || o == "" && write && !bearer {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		if login {
			if !g.use(r.URL.Query().Get("code")) {
				http.Error(w, "this login link is used up or wrong; ask the application for a new one", http.StatusUnauthorized)
				return
			}
			// Host-only (no Domain), so a.localhost never gets it.
			http.SetCookie(w, &http.Cookie{Name: g.cookie, Value: g.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			// A page, not a redirect: after a link from another site, a
			// redirect's next request still counts as cross-site and goes
			// without the Strict cookie. A refresh from this page is same-origin.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><meta http-equiv="refresh" content="0;url=/"><title>Logged in</title><a href="/">Go on</a>`)
			return
		}
		if !bearer && !g.cookieMatches(r) {
			http.Error(w, "open a login link from the application", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == LinkPath {
			if r.Method != http.MethodPost || !bearer {
				http.Error(w, "a new login link needs a POST with the bearer token", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			fmt.Fprintln(w, g.URL())
			return
		}
		next.ServeHTTP(w, r)
	})
}

// cookieMatches looks at every cookie of guard's name, since a page on another
// port of the same host can set one that comes first.
func (g *Guard) cookieMatches(r *http.Request) bool {
	for _, c := range r.Cookies() {
		if c.Name == g.cookie && g.match(c.Value) {
			return true
		}
	}
	return false
}

func (g *Guard) match(t string) bool {
	return subtle.ConstantTimeCompare([]byte(t), []byte(g.token)) == 1
}

func (g *Guard) headers(h http.Header) {
	frames := []string{}
	if g.frames != nil {
		for _, o := range g.frames() {
			// Only a bare origin with a plain host, so nothing can end the
			// directive early or widen it.
			u, err := url.Parse(o)
			if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Scheme+"://"+u.Host == o &&
				u.Hostname() != "" && !strings.ContainsAny(o, " ;,'\"*") {
				frames = append(frames, o)
			}
		}
	}
	if len(frames) == 0 {
		frames = []string{"'none'"}
	}
	csp := "default-src 'self'; frame-ancestors 'none'; frame-src " + strings.Join(frames, " ") +
		"; object-src 'none'; base-uri 'none'; form-action 'self'"
	if g.csp != "" {
		csp += "; " + g.csp
	}
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), usb=(), serial=(), payment=()")
	h.Set("Cache-Control", "no-store") // a handler may allow caching for its own answers
}

// TokenFile writes the address and the token to path, one per line, for the
// cli. The file is readable by this user only and replaced whole.
func (g *Guard) TokenFile(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".token-*") // mode 0600
	if err != nil {
		return err
	}
	_, err = f.WriteString(g.addr + "\n" + g.token + "\n")
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path) // replaces a link at path; never follows it
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// ReadTokenFile reads back what TokenFile wrote. On Unix it refuses a file,
// or a folder, that another user owns or that others may change, and a link.
func ReadTokenFile(path string) (addr, token string, err error) {
	b, err := readPrivate(path)
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		return "", "", fmt.Errorf("guard: %s: want two lines, address and token", path)
	}
	return lines[0], lines[1], nil
}
