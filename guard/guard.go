// Package guard decides who may reach an application's HTTP: the person with
// the token, through the application's own host name and origin. A token is
// needed on loopback too, since the agent's own programs can reach loopback.
// Guard logs nothing, so neither the token nor a query string is written down.
package guard

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// LoginPath takes the token from the query, sets the cookie and sends the
// browser on to "/", so the token leaves the address bar.
const LoginPath = "/_bittle/login"

type Options struct {
	Token  string          // empty: a new random 128-bit token; else letters and digits
	Addr   string          // the listen address, host:port, as the browser reaches it
	Frames func() []string // origins a page may frame, usually tunnel's list; nil: none
	CSP    string          // more CSP directives, appended as they are
}

type Guard struct {
	token, addr, cookie, csp string
	hosts                    map[string]bool
	frames                   func() []string
}

func New(o Options) (*Guard, error) {
	_, port, err := net.SplitHostPort(o.Addr)
	if err != nil {
		return nil, fmt.Errorf("guard: listen address: %w", err)
	}
	if o.Token == "" {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		o.Token = hex.EncodeToString(b)
	}
	// Cookies are not kept apart by port, so the name carries it.
	g := &Guard{token: o.Token, addr: o.Addr, cookie: "bittle_" + port, csp: o.CSP, frames: o.Frames,
		hosts: map[string]bool{strings.ToLower(o.Addr): true}}
	for _, h := range []string{"localhost", "127.0.0.1", "::1"} {
		g.hosts[net.JoinHostPort(h, port)] = true
	}
	return g, nil
}

// URL is the person's login link, to print or open in a browser.
func (g *Guard) URL() string {
	return "http://" + g.addr + LoginPath + "?token=" + url.QueryEscape(g.token)
}

func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.headers(w.Header())
		// A foreign name pointed at loopback (DNS rebinding) is refused.
		if !g.hosts[strings.ToLower(r.Host)] {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		// Same-site is refused too: a tunnel's page on a.localhost is same-site.
		if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" && s != "none" {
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
		if r.URL.Path == LoginPath && r.Method == http.MethodGet {
			if !g.match(r.URL.Query().Get("token")) {
				http.Error(w, "wrong token", http.StatusUnauthorized)
				return
			}
			// Host-only (no Domain), so a.localhost never gets it.
			http.SetCookie(w, &http.Cookie{Name: g.cookie, Value: g.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		if c, err := r.Cookie(g.cookie); !bearer && (err != nil || !g.match(c.Value)) {
			http.Error(w, "open the login link the application printed", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (g *Guard) match(t string) bool {
	return subtle.ConstantTimeCompare([]byte(t), []byte(g.token)) == 1
}

func (g *Guard) headers(h http.Header) {
	frames := []string{}
	if g.frames != nil {
		for _, o := range g.frames() {
			// Only a bare origin, so nothing can end the directive early.
			u, err := url.Parse(o)
			if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Scheme+"://"+u.Host == o && !strings.ContainsAny(o, " ;,'\"") {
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
}

// TokenFile writes the address and the token to path, one per line, readable
// by this user only, for the cli. The file is replaced whole.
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
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// ReadTokenFile reads back what TokenFile wrote.
func ReadTokenFile(path string) (addr, token string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 {
		return "", "", fmt.Errorf("guard: %s: want two lines, address and token", path)
	}
	return lines[0], lines[1], nil
}
