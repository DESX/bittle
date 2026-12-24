package tunnel

import (
	"context"
	"crypto/subtle"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/textproto"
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

// csp is the policy every answer of a tunnel carries, beside any of the far
// end's own: a second policy only narrows. The tunnel's page may fetch,
// frame and post forms only to its own origin, so it is no launch point into
// the person's loopback (another local server, another tunnel), and only the
// application (Options.Ancestors) may frame it.
func csp(ancestors []string) string {
	frame := "'self'"
	for _, a := range ancestors {
		if u, err := url.Parse(a); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" &&
			!strings.ContainsAny(a, " ;,'") {
			frame += " " + u.Scheme + "://" + u.Host
		}
	}
	return "connect-src 'self'; frame-src 'self'; form-action 'self'; frame-ancestors " + frame
}

// proxy serves one tunnel at its own origin. Every request must name the
// tunnel's host; a websocket or anything but GET and HEAD must come from its
// exact origin; a request from another site may only load it as a page; and
// all but the login path need the tunnel's cookie.
func (ts *Tunnels) proxy(t *Tunnel) http.Handler {
	rp := &httputil.ReverseProxy{
		Transport: informational{&http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", t.socket)
			},
			ResponseHeaderTimeout: time.Minute,
		}},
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
		w.Header().Set("Content-Security-Policy", ts.csp)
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
		if !loggedIn(t, r) {
			http.Error(w, "this tunnel needs its login link", http.StatusUnauthorized)
			return
		}
		rp.ServeHTTP(w, r)
	})
}

// loggedIn is true if any cookie of the tunnel's name holds its value: a page
// of another port of the host name can set one of that name that comes first.
func loggedIn(t *Tunnel, r *http.Request) bool {
	ok := false
	for _, c := range r.Cookies() {
		if c.Name == cookieName && subtle.ConstantTimeCompare([]byte(c.Value), []byte(t.cookie)) == 1 {
			ok = true
		}
	}
	return ok
}

// login turns a one-time code into the cookie, then goes to a clean URL.
// The cookie is SameSite=None, since the tunnel's page is shown in a frame
// of another site, the application's; the checks above stand in for SameSite.
// It is set twice (see sameSite): browsers that store a Secure cookie on
// http://*.localhost keep the second, the others (WebKit) the first.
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
	for _, line := range sameSite(cookieName + "=" + t.cookie + "; Path=/; HttpOnly") {
		w.Header().Add("Set-Cookie", line)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// passed are the request headers that go on to the far end, besides its own
// cookies and the Origin, which is rewritten. Every other header a browser
// adds by itself (Referer, Sec-Fetch-*, client hints, Forwarded, Proxy-*) is
// dropped. Authorization passes: a browser sends it to an origin only from
// that origin's own challenge or script, and each tunnel's origin is new.
var passed = map[string]bool{
	"Accept": true, "Accept-Encoding": true, "Accept-Language": true, "Authorization": true,
	"Cache-Control": true, "Content-Encoding": true, "Content-Language": true, "Content-Type": true,
	"Last-Event-Id": true, "Pragma": true, "Range": true, "User-Agent": true,
	"Connection": true, "Te": true, "Upgrade": true, // the proxy's own, after it dropped the hop-by-hop ones
}

// passes is true for a header in passed, a conditional (If-*), a websocket's
// own, or an X- header that the tunnel's page set for its far end (a
// browser adds none by itself), but not the forwarding ones.
func passes(k string) bool {
	return passed[k] || strings.HasPrefix(k, "If-") || strings.HasPrefix(k, "Sec-Websocket-") ||
		strings.HasPrefix(k, "X-") && !strings.HasPrefix(k, "X-Forwarded-") && k != "X-Real-Ip"
}

// outbound passes on only what belongs to the far end: the headers above and
// the cookies it set itself. The far end sees its own host and origin.
func (ts *Tunnels) outbound(t *Tunnel, r *httputil.ProxyRequest) {
	r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = "http", t.Remote, t.Remote
	for k := range r.Out.Header {
		if !passes(k) {
			delete(r.Out.Header, k)
		}
	}
	ts.mu.Lock()
	var keep []string
	for _, c := range r.In.Cookies() {
		if t.far[c.Name] && c.Name != cookieName {
			keep = append(keep, c.String())
		}
	}
	ts.mu.Unlock()
	if len(keep) > 0 {
		r.Out.Header.Set("Cookie", strings.Join(keep, "; "))
	}
	if r.In.Header.Get("Origin") == t.Origin {
		r.Out.Header.Set("Origin", "http://"+t.Remote)
	}
}

// informational keeps only Link in a 1xx answer (103 Early Hints): the
// reverse proxy passes those on as they come, before ModifyResponse, so a
// Set-Cookie in one would skip inbound. Its trace hook is added to the
// request last, so it runs before the proxy's own, on the same header map.
type informational struct{ http.RoundTripper }

func (i informational) RoundTrip(r *http.Request) (*http.Response, error) {
	trace := &httptrace.ClientTrace{Got1xxResponse: func(_ int, h textproto.MIMEHeader) error {
		for k := range h {
			if k != "Link" {
				delete(h, k)
			}
		}
		return nil
	}}
	return i.RoundTripper.RoundTrip(r.WithContext(httptrace.WithClientTrace(r.Context(), trace)))
}

// inbound drops a cookie of the tunnel's name, one without a name (a
// browser takes "=a=b" as a cookie "a" of value "b") and any CORS grant, and
// remembers which cookies the far end uses.
func (ts *Tunnels) inbound(t *Tunnel, r *http.Response) {
	h := r.Header
	var keep []string
	ts.mu.Lock()
	for _, line := range h.Values("Set-Cookie") {
		name, _, ok := strings.Cut(line, "=")
		if name = strings.TrimSpace(name); ok && name != "" && name != cookieName {
			t.far[name] = true
			keep = append(keep, framed(line)...)
		}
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
// site, as sameSite does.
func framed(line string) []string {
	var parts []string
	for i, p := range strings.Split(line, ";") {
		a := strings.ToLower(strings.TrimSpace(p))
		if i == 0 || !strings.HasPrefix(a, "samesite") && !strings.HasPrefix(a, "domain") && a != "secure" {
			parts = append(parts, p)
		}
	}
	return sameSite(strings.Join(parts, ";"))
}

// sameSite gives a cookie twice. A frame of another site needs SameSite=None,
// which needs Secure; Chromium and Firefox store a Secure cookie from
// http://*.localhost, WebKit does not. So first the cookie without Secure,
// SameSite=Lax, which WebKit keeps (a tab works there; WebKit blocks a
// frame's cookies anyway), then with Secure and SameSite=None, which replaces
// it in the others. Secure adds nothing here: the tunnel is plain HTTP on
// loopback, and its cookies are host-only, so they never cross a network.
func sameSite(line string) []string {
	return []string{line + "; SameSite=Lax", line + "; SameSite=None; Secure"}
}
