package tunnel

import (
	"context"
	"crypto/subtle"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

const (
	loginPath  = "/_bittle/login"
	cookieName = "bittle-tunnel"
)

// quiet keeps net/http's own messages, which can hold a URL, out of the logs.
var quiet = log.New(discard{}, "", 0)

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// proxy serves one tunnel at its own origin. Every request must name the
// tunnel's host; a websocket or anything but GET and HEAD must come from its
// exact origin; a request from another site may only load it as a page; and
// all but the login path need the tunnel's cookie.
func (ts *Tunnels) proxy(t *Tunnel) http.Handler {
	rp := &httputil.ReverseProxy{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", t.socket)
			},
			ResponseHeaderTimeout: time.Minute,
		},
		Rewrite:        func(r *httputil.ProxyRequest) { ts.outbound(t, r) },
		ModifyResponse: func(r *http.Response) error { ts.inbound(t, r); return nil },
		ErrorLog:       quiet,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err // without the URL and its query
			}
			ts.o.Logf("tunnel %s: %v", t.Name, err)
			http.Error(w, "the tunnel's far end does not answer", http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		upgrade := r.Header.Get("Upgrade") != ""
		site, mode := r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Sec-Fetch-Mode")
		switch {
		case r.Host != t.host:
			http.Error(w, "wrong host", http.StatusMisdirectedRequest)
			return
		case (upgrade || r.Method != "GET" && r.Method != "HEAD") && r.Header.Get("Origin") != t.Origin:
			http.Error(w, "wrong origin", http.StatusForbidden)
			return
		case site != "" && site != "same-origin" && site != "none" && mode != "navigate":
			http.Error(w, "not from another site", http.StatusForbidden)
			return
		case r.URL.Path == loginPath:
			ts.login(t, w, r)
			return
		}
		c, err := r.Cookie(cookieName)
		if err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(t.cookie)) != 1 {
			http.Error(w, "this tunnel needs its login link", http.StatusUnauthorized)
			return
		}
		rp.ServeHTTP(w, r)
	})
}

// login turns a one-time code into the cookie, then goes to a clean URL.
// The cookie is SameSite=None, since the tunnel's page is shown in a frame
// of another site, the application's; the checks above stand in for SameSite.
func (ts *Tunnels) login(t *Tunnel, w http.ResponseWriter, r *http.Request) {
	code := r.URL.Query().Get("code")
	ts.mu.Lock()
	at, ok := t.codes[code]
	delete(t.codes, code)
	ts.mu.Unlock()
	if !ok || time.Since(at) > 2*time.Minute {
		http.Error(w, "this login link is used or old; ask for a new one", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: t.cookie, Path: "/",
		HttpOnly: true, Secure: true, SameSite: http.SameSiteNoneMode})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// outbound passes on only what belongs to the far end: its own cookies, and
// a login it asked for. The far end sees its own host and origin.
func (ts *Tunnels) outbound(t *Tunnel, r *httputil.ProxyRequest) {
	r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = "http", t.Remote, t.Remote
	ts.mu.Lock()
	far, auth := t.far, t.auth
	var keep []string
	for _, c := range r.In.Cookies() {
		if far[c.Name] && c.Name != cookieName {
			keep = append(keep, c.String())
		}
	}
	ts.mu.Unlock()
	r.Out.Header.Del("Cookie")
	if len(keep) > 0 {
		r.Out.Header.Set("Cookie", strings.Join(keep, "; "))
	}
	if !auth {
		r.Out.Header.Del("Authorization")
	}
	r.Out.Header.Del("Proxy-Authorization")
	r.Out.Header.Del("Referer")
	if r.In.Header.Get("Origin") == t.Origin {
		r.Out.Header.Set("Origin", "http://"+t.Remote)
	}
}

// inbound drops a cookie of the tunnel's name and any CORS grant, and
// remembers which cookies and logins the far end uses.
func (ts *Tunnels) inbound(t *Tunnel, r *http.Response) {
	h := r.Header
	var keep []string
	ts.mu.Lock()
	for _, line := range h.Values("Set-Cookie") {
		name, _, ok := strings.Cut(line, "=")
		if name = strings.TrimSpace(name); ok && name != cookieName {
			t.far[name] = true
			keep = append(keep, framed(line))
		}
	}
	if h.Get("WWW-Authenticate") != "" {
		t.auth = true
	}
	ts.mu.Unlock()
	h.Del("Set-Cookie")
	for _, line := range keep {
		h.Add("Set-Cookie", line)
	}
	for k := range h {
		if strings.HasPrefix(k, "Access-Control-") {
			h.Del(k)
		}
	}
	if loc := h.Get("Location"); strings.HasPrefix(loc, "http://"+t.Remote+"/") {
		h.Set("Location", t.Origin+strings.TrimPrefix(loc, "http://"+t.Remote))
	}
	h.Set("Referrer-Policy", "no-referrer")
}

// framed makes a cookie of the far end host-only, so no Domain spreads it to
// other tunnels, and lets it work in the application's frame, which is another
// site: SameSite=None, which needs Secure (allowed on localhost).
func framed(line string) string {
	var parts []string
	for i, p := range strings.Split(line, ";") {
		a := strings.ToLower(strings.TrimSpace(p))
		if i == 0 || !strings.HasPrefix(a, "samesite") && !strings.HasPrefix(a, "domain") && a != "secure" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ";") + "; SameSite=None; Secure"
}
