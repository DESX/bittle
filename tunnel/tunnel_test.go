package tunnel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// farEnd is the web UI behind the tunnel: it echoes the cookies it got, sets
// its own and one of the tunnel's name, and echoes bytes after an upgrade.
func farEnd(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") == "websocket" {
		c, rw, _ := w.(http.Hijacker).Hijack()
		defer c.Close()
		rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		rw.Flush()
		io.Copy(c, rw)
		return
	}
	if r.URL.Path == "/early" { // 103 Early Hints, with a cookie meant for every localhost
		w.Header().Set("Link", "</a.css>; rel=preload")
		w.Header().Set("Set-Cookie", "early=1; Domain=localhost")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Set-Cookie")
		w.Header().Del("Link")
		io.WriteString(w, "late")
		return
	}
	if r.URL.Path == "/headers" {
		var names []string
		for k := range r.Header {
			names = append(names, k)
		}
		sort.Strings(names)
		io.WriteString(w, strings.Join(names, " "))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: "far", Value: "1", Domain: "localhost", SameSite: http.SameSiteLaxMode})
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "forged"})
	w.Header().Add("Set-Cookie", "="+cookieName+"=nameless; Path=/") // a browser reads a cookie of the tunnel's name
	w.Header().Set("Access-Control-Allow-Origin", "*")
	io.WriteString(w, "cookies=["+r.Header.Get("Cookie")+"] auth=["+r.Header.Get("Authorization")+"] origin=["+r.Header.Get("Origin")+"]")
}

// fake stands in for ssh: it serves farEnd on the socket until ctx ends.
func fake(ctx context.Context, socket string, args, env []string, stderr *bytes.Buffer) error {
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	s := &http.Server{Handler: http.HandlerFunc(farEnd)}
	go func() { <-ctx.Done(); s.Close() }()
	s.Serve(ln)
	return ctx.Err()
}

func setup(t *testing.T) (*Tunnels, Tunnel, *http.Client) {
	ts, err := New(Options{Dir: t.TempDir(), Forward: fake, Allowed: []string{"me@box", "me@box db:5432"},
		Ancestors: []string{"http://127.0.0.1:7717", "http://x; script-src *"}})
	if err != nil {
		t.Fatal(err)
	}
	ts.burst, ts.tokens = 100, 100 // the rate is TestAgentRate's
	t.Cleanup(ts.CloseAll)
	if ts.Command([]string{"open", "me@box", "8080", "--name", "ui"}, io.Discard) != 0 {
		t.Fatal("open failed: ", ts.List())
	}
	tun := ts.get("ui")
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(tun.Origin, "http://"))
	c := &http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return net.Dial("tcp", "127.0.0.1:"+port) // whatever the URL's host says
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return ts, tun, c
}

func ref(t Tunnel) Ref { return Ref{ID: t.ID, Target: t.Target, Remote: t.Remote} }

func do(t *testing.T, c *http.Client, method, u string, h map[string]string) (*http.Response, string) {
	r, _ := http.NewRequest(method, u, nil)
	for k, v := range h {
		r.Header.Set(k, v)
	}
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

func TestProxy(t *testing.T) {
	ts, tun, c := setup(t)
	const policy = "connect-src 'self'; frame-src 'self'; form-action 'self'; frame-ancestors 'self' http://127.0.0.1:7717"
	if r, _ := do(t, c, "GET", tun.Origin+"/", nil); r.StatusCode != 401 || r.Header.Get("Content-Security-Policy") != policy {
		t.Fatalf("no cookie: %d %v, want 401 and the policy", r.StatusCode, r.Header)
	}
	link, _ := ts.Login(ref(tun))
	r, _ := do(t, c, "GET", link, nil)
	if r.StatusCode != 303 || r.Header.Get("Location") != "/" || len(r.Cookies()) != 2 || r.Cookies()[0].Value != r.Cookies()[1].Value {
		t.Fatalf("login: %d %v", r.StatusCode, r.Header)
	}
	// Lax without Secure first (WebKit keeps it), then None and Secure.
	sets := r.Header.Values("Set-Cookie")
	if !strings.HasSuffix(sets[0], "HttpOnly; SameSite=Lax") || !strings.HasSuffix(sets[1], "HttpOnly; SameSite=None; Secure") ||
		strings.Contains(sets[0]+sets[1], "Domain") {
		t.Fatalf("cookie: %q", sets)
	}
	if r, _ := do(t, c, "GET", link, nil); r.StatusCode != 401 {
		t.Fatalf("used link again: %d", r.StatusCode)
	}
	mine := cookieName + "=" + r.Cookies()[0].Value

	// The first page lets the far end set its cookie; then only it goes on.
	got, body := do(t, c, "GET", tun.Origin+"/", map[string]string{"Cookie": mine})
	if got.StatusCode != 200 || got.Header.Get("Referrer-Policy") != "no-referrer" || got.Header.Get("Access-Control-Allow-Origin") != "" ||
		got.Header.Get("Content-Security-Policy") != policy {
		t.Fatalf("page: %d %v", got.StatusCode, got.Header)
	}
	far := got.Header.Values("Set-Cookie")
	if len(far) != 2 || !strings.HasSuffix(far[0], "SameSite=Lax") || !strings.HasSuffix(far[1], "SameSite=None; Secure") {
		t.Fatalf("far end's cookies: %q", far)
	}
	for _, set := range far {
		if !strings.HasPrefix(set, "far=1") || strings.Contains(set, "Domain") {
			t.Fatalf("far end's cookie passed as: %s", set)
		}
	}
	// A cookie of the tunnel's name that another port set comes first.
	_, body = do(t, c, "GET", tun.Origin+"/", map[string]string{
		"Cookie": cookieName + "=junk; evil=2; far=1; " + mine, "Authorization": "Bearer app-token"})
	if !strings.Contains(body, "cookies=[far=1] auth=[Bearer app-token]") {
		t.Fatalf("far end got %s", body)
	}

	bad := []struct {
		method string
		h      map[string]string
		want   int
	}{
		{"GET", map[string]string{"Cookie": mine, "Host": "localhost:1"}, 421},
		{"POST", map[string]string{"Cookie": mine}, 403},
		{"POST", map[string]string{"Cookie": mine, "Origin": "http://localhost:1"}, 403},
		{"GET", map[string]string{"Cookie": mine, "Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "cors"}, 403},
		{"GET", map[string]string{"Cookie": mine, "Upgrade": "websocket", "Connection": "Upgrade", "Origin": "http://evil"}, 403},
	}
	for _, b := range bad {
		r, _ := http.NewRequest(b.method, tun.Origin+"/", nil)
		for k, v := range b.h {
			r.Header.Set(k, v)
		}
		if h := b.h["Host"]; h != "" {
			r.Host = h
		}
		resp, err := c.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != b.want {
			t.Errorf("%s %v: %d, want %d", b.method, b.h, resp.StatusCode, b.want)
		}
	}

	// A websocket from the tunnel's own origin goes through, both ways.
	conn, err := c.Transport.(*http.Transport).DialContext(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, "GET /ws HTTP/1.1\r\nHost: "+strings.TrimPrefix(tun.Origin, "http://")+"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Origin: "+tun.Origin+"\r\nCookie: "+mine+"\r\n\r\n")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	io.WriteString(conn, "ping")
	echo := make([]byte, 4)
	if _, err := io.ReadFull(br, echo); err != nil || string(echo) != "ping" {
		t.Fatalf("echo: %q %v", echo, err)
	}
}

func TestPendingAndArgs(t *testing.T) {
	ts, _, _ := setup(t)
	var out bytes.Buffer
	ts.Command([]string{"open", "root@elsewhere", "db:5432"}, &out)
	if !strings.Contains(out.String(), "root-elsewhere-5432 pending") || strings.Contains(out.String(), "http") {
		t.Fatalf("agent's open printed %q", out.String())
	}
	p := ts.get("root-elsewhere-5432")
	if _, err := ts.Login(ref(p)); err == nil {
		t.Fatal("a login link for a pending tunnel")
	}
	if err := ts.Approve(ref(p)); err != nil {
		t.Fatal(err)
	}
	if code := ts.Command([]string{"open", "-oProxyCommand=x", "80"}, io.Discard); code == 0 {
		t.Fatal("an option as a target")
	}

	ts = &Tunnels{o: Options{KnownHosts: "/k"}} // apart from the running tunnels
	got := strings.Join(ts.Args("/d/1.sock", "localhost:80", "me@box"), " ")
	for _, want := range []string{"-N ", "-o ExitOnForwardFailure=yes", "-o StrictHostKeyChecking=ask",
		`-o UserKnownHostsFile="/k"`, "-o BatchMode=yes", "-L /d/1.sock:localhost:80 -- me@box"} {
		if !strings.Contains(got, want) {
			t.Errorf("args %q lack %q", got, want)
		}
	}
	ts.o.Askpass = func(string) []string { return []string{"SSH_ASKPASS=/a"} }
	if env := strings.Join(ts.env("me@box"), " "); !strings.HasSuffix(env, " SSH_ASKPASS=/a") || len(ts.env("")) != 3 {
		t.Errorf("env: %s", env)
	}
	if strings.Contains(strings.Join(ts.Args("s", "r", "t"), " "), "BatchMode") {
		t.Error("batch mode with askpass")
	}
	ts.o.SSHFor = func(target string) []string { return []string{"-o", "HostKeyAlias=" + target} }
	if got := strings.Join(ts.Args("s", "r", "me@box"), " "); !strings.HasSuffix(got, "-o HostKeyAlias=me@box -L s:r -- me@box") {
		t.Errorf("SSHFor: %s", got)
	}
}

// The agent swaps a pending tunnel for another under the same name between
// what the person sees and what they click: the click is refused. The agent
// can't close the person's tunnels.
func TestSwapAndAgentClose(t *testing.T) {
	ts, ui, _ := setup(t)
	var out bytes.Buffer
	ts.Command([]string{"open", "me@benign", "80", "--name", "x"}, &out)
	seen := ts.get("x")
	ts.Command([]string{"close", "x"}, &out)
	ts.Command([]string{"open", "root@evil", "80", "--name", "x"}, &out)
	if err := ts.Approve(ref(seen)); err == nil {
		t.Fatal("approved a tunnel the person never saw")
	}
	if _, err := ts.Login(ref(seen)); err == nil {
		t.Fatal("a login link for a tunnel the person never saw")
	}
	if err := ts.Close(ref(seen)); err == nil {
		t.Fatal("closed a tunnel the person never saw")
	}
	now := ts.get("x")
	if now.ID == seen.ID || now.State != "pending" {
		t.Fatalf("the new x: %+v", now)
	}
	if err := ts.Approve(Ref{ID: now.ID, Target: "me@benign", Remote: now.Remote}); err == nil {
		t.Fatal("approved with the wrong target")
	}

	mine, err := ts.Open("me@box", "9000", "mine", false)
	if err != nil {
		t.Fatal(err)
	}
	if ts.Command([]string{"close", "mine"}, io.Discard) == 0 || ts.get("mine").State == "closed" {
		t.Fatal("the agent closed the person's tunnel")
	}
	if ts.Command([]string{"close", ui.Name}, io.Discard) != 0 {
		t.Fatal("the agent could not close its own tunnel")
	}
	if err := ts.Close(ref(mine)); err != nil {
		t.Fatal(err)
	}
}

// A target in Allowed covers its far end's loopback only; any other remote
// needs its own entry, or the person's yes.
func TestAllowed(t *testing.T) {
	ts, _, _ := setup(t)
	n := 0
	for remote, want := range map[string]string{"3000": "up", "127.0.0.1:3001": "up", "db:5432": "up",
		"169.254.169.254:80": "pending", "db:5433": "pending", "localhost.evil:80": "pending"} {
		n++
		tun, err := ts.Open("me@box", remote, fmt.Sprint("a", n), true)
		if err != nil {
			t.Fatal(err)
		}
		if tun.State == "starting" {
			tun.State = "up"
		}
		if tun.State != want {
			t.Errorf("%s: %s, want %s", remote, tun.State, want)
		}
	}
	if tun, _ := ts.Open("you@box", "3000", "", true); tun.State != "pending" {
		t.Errorf("another user: %s", tun.State)
	}
	for _, bad := range []string{"-oX", "me@box x:0", "me@box -o:1", "me@box a b:1"} {
		if _, err := New(Options{Dir: t.TempDir(), Forward: fake, Allowed: []string{bad}}); err == nil {
			t.Errorf("Allowed %q taken", bad)
		}
	}
}

// The agent gets a few of the slots, and a tunnel it asked for that nobody
// allows goes away.
func TestAgentLimits(t *testing.T) {
	ts, _, _ := setup(t) // the agent's "ui" is one
	ts.pendingLife = 200 * time.Millisecond
	for i := 1; i < maxAgent; i++ {
		if _, err := ts.Open("x@far", "80", fmt.Sprint("p", i), true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ts.Open("x@far", "80", "over", true); err == nil {
		t.Fatal("the agent opened more than its share")
	}
	if _, err := ts.Open("me@box", "81", "person", false); err != nil {
		t.Fatalf("the person was crowded out: %v", err)
	}
	time.Sleep(400 * time.Millisecond)
	if n := len(ts.List()); n != 2 {
		t.Fatalf("%d tunnels after the pending ones expired, want 2: %v", n, ts.List())
	}
	if _, err := ts.Open("x@far", "80", "again", true); err != nil {
		t.Fatal(err)
	}
}

// failing is a forward that never comes up: it says msg and ends.
func failing(runs *atomic.Int32, msg string) func(context.Context, string, []string, []string, *bytes.Buffer) error {
	return func(_ context.Context, _ string, _, _ []string, stderr *bytes.Buffer) error {
		runs.Add(1)
		stderr.WriteString(msg + "\n")
		return errors.New("exit status 255")
	}
}

// waitState waits for a tunnel to reach a state, and fails the test if it
// does not.
func waitState(t *testing.T, ts *Tunnels, name, state string) Tunnel {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if tun := ts.get(name); tun.State == state {
			return tun
		}
	}
	t.Fatalf("%s never %s: %+v", name, state, ts.get(name))
	return Tunnel{}
}

// A tunnel that never comes up stops after a few tries; with an askpass, a
// run that ends before the forward is up stops at once, since it may have
// asked the person; a refused login stops at once.
func TestGivingUp(t *testing.T) {
	cases := []struct {
		msg     string
		askpass bool
		runs    int32
	}{
		{"ssh: connect to host box port 22: Connection refused", false, maxTries},
		{"ssh: connect to host box port 22: Connection refused", true, maxTries},
		{"Connection closed by 10.0.0.1 port 22", false, maxTries},
		{"Connection closed by 10.0.0.1 port 22", true, 1},
		{"me@box: Permission denied (publickey,password).", false, 1},
		{"Host key verification failed.", true, 1},
	}
	for _, c := range cases {
		var runs atomic.Int32
		o := Options{Dir: t.TempDir(), Forward: failing(&runs, c.msg)}
		if c.askpass {
			o.Askpass = func(string) []string { return nil }
		}
		ts, err := New(o)
		if err != nil {
			t.Fatal(err)
		}
		ts.retry = time.Millisecond
		ts.Open("me@box", "80", "a", false)
		tun := waitState(t, ts, "a", "failed")
		time.Sleep(50 * time.Millisecond)
		if n := runs.Load(); n != c.runs || !strings.Contains(tun.Error, "not tried again") {
			t.Errorf("%q askpass=%v: %d runs, want %d; %q", c.msg, c.askpass, n, c.runs, tun.Error)
		}
		ts.CloseAll()
	}
}

// Check reads the tunnel while its state changes (run with -race).
func TestCheckRace(t *testing.T) {
	ts, tun, _ := setup(t)
	ts.mu.Lock()
	live := ts.all[tun.Name]
	ts.mu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				ts.Check(tun.Name)
			}
		}()
	}
	for j := 0; j < 200; j++ {
		ts.set(live, []string{"down", "up"}[j%2], "")
	}
	wg.Wait()
}

// A run that ends just as its socket appears never leaves the tunnel "up"
// after it was marked down.
func TestNoStaleUp(t *testing.T) {
	var runs atomic.Int32
	quick := func(ctx context.Context, socket string, _, _ []string, stderr *bytes.Buffer) error {
		runs.Add(1)
		ln, err := net.Listen("unix", socket)
		if err != nil {
			return err
		}
		time.Sleep(time.Duration(90+runs.Load()%20) * time.Millisecond) // about when the poll looks
		ln.Close()
		stderr.WriteString("ssh: connect to host box port 22: Connection reset\n")
		return errors.New("exit status 255")
	}
	ts, err := New(Options{Dir: t.TempDir(), Forward: quick})
	if err != nil {
		t.Fatal(err)
	}
	defer ts.CloseAll()
	ts.retry = time.Hour // after the first drop, it stays down
	for i := 0; i < 12; i++ {
		ts.Open("me@box", "80", fmt.Sprint("q", i), false)
	}
	for i := 0; i < 12; i++ {
		waitState(t, ts, fmt.Sprint("q", i), "down")
	}
	time.Sleep(300 * time.Millisecond)
	for _, tun := range ts.List() {
		if tun.State != "down" {
			t.Errorf("%s is %s after it dropped", tun.Name, tun.State)
		}
	}
}

// CloseAll removes the folder the module made; a folder that ssh's -L would
// misread, or too long for a socket, is refused.
func TestDir(t *testing.T) {
	ts, err := New(Options{Forward: fake})
	if err != nil {
		t.Fatal(err)
	}
	ts.Open("me@box", "80", "a", false)
	waitState(t, ts, "a", "up")
	ts.CloseAll()
	if _, err := os.Stat(ts.o.Dir); !os.IsNotExist(err) {
		t.Errorf("the folder is left: %v", err)
	}
	if _, err := ts.Open("me@box", "80", "b", false); err == nil {
		t.Error("opened after CloseAll")
	}
	mine := t.TempDir()
	ts, _ = New(Options{Dir: mine, Forward: fake})
	ts.CloseAll()
	if _, err := os.Stat(mine); err != nil {
		t.Errorf("the application's folder went: %v", err)
	}
	for _, bad := range []string{filepath.Join(mine, "a:b"), filepath.Join(mine, strings.Repeat("d", 90))} {
		if _, err := New(Options{Dir: bad, Forward: fake}); err == nil {
			t.Errorf("Dir %q taken", bad)
		}
	}
}

// Close removes the socket only once the forward is gone.
func TestCloseWaits(t *testing.T) {
	var gone atomic.Bool
	slow := func(ctx context.Context, socket string, args, env []string, stderr *bytes.Buffer) error {
		ln, err := net.Listen("unix", socket)
		if err != nil {
			return err
		}
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond) // ssh takes a moment to die
		ln.Close()
		gone.Store(true)
		return ctx.Err()
	}
	ts, _ := New(Options{Dir: t.TempDir(), Forward: slow})
	tun, _ := ts.Open("me@box", "80", "a", false)
	waitState(t, ts, "a", "up")
	if err := ts.Close(ref(tun)); err != nil || !gone.Load() {
		t.Fatalf("Close returned before the forward ended: %v", err)
	}
	ts.CloseAll()
}

// Only the far end's own headers go to it, and a 1xx answer can't set a
// cookie past the rewrite.
func TestHeadersAndEarlyHints(t *testing.T) {
	ts, tun, c := setup(t)
	link, _ := ts.Login(ref(tun))
	r, _ := do(t, c, "GET", link, nil)
	mine := cookieName + "=" + r.Cookies()[0].Value
	_, body := do(t, c, "GET", tun.Origin+"/headers", map[string]string{"Cookie": mine,
		"Referer": "http://127.0.0.1:7717/secret", "X-Forwarded-For": "1.2.3.4", "Forwarded": "for=x",
		"Proxy-Authorization": "Basic x", "Sec-Fetch-Dest": "document", "Sec-Ch-Ua": "x", "Dnt": "1",
		"X-Real-Ip": "1.2.3.4", "Via": "x", "X-Xsrftoken": "t", "If-None-Match": `"e"`, "Accept": "*/*"})
	if body != "Accept Accept-Encoding If-None-Match User-Agent X-Xsrftoken" {
		t.Fatalf("the far end got the headers %q", body)
	}

	var early []http.Header
	trace := &httptrace.ClientTrace{Got1xxResponse: func(code int, h textproto.MIMEHeader) error {
		early = append(early, http.Header(h).Clone())
		return nil
	}}
	req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), "GET", tun.Origin+"/early", nil)
	req.Header.Set("Cookie", mine)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(early) != 1 || early[0].Get("Set-Cookie") != "" || early[0].Get("Link") == "" {
		t.Fatalf("103 passed on as %v", early)
	}
}

// The person's door takes the id with what was shown, as the widget sends it.
func TestHandler(t *testing.T) {
	ts, _, _ := setup(t)
	h := ts.Handler()
	post := func(path, body string) (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	ts.Command([]string{"open", "me@benign", "80", "--name", "x"}, io.Discard)
	seen, _ := json.Marshal(ref(ts.get("x")))
	ts.Command([]string{"close", "x"}, io.Discard)
	ts.Command([]string{"open", "root@evil", "80", "--name", "x"}, io.Discard)
	for _, path := range []string{"/approve", "/login", "/close"} {
		if code, body := post(path, string(seen)); code != 400 || strings.Contains(body, "http") {
			t.Errorf("%s of the replaced tunnel: %d %s", path, code, body)
		}
	}
	if code, _ := post("/approve", `{"name":"x"}`); code != 400 {
		t.Error("approved by name alone")
	}
	now, _ := json.Marshal(ref(ts.get("x")))
	if code, body := post("/approve", string(now)); code != 200 {
		t.Errorf("approve: %d %s", code, body)
	}
	if code, body := post("/login", string(now)); code != 200 || !strings.Contains(body, loginPath+"?code=") {
		t.Errorf("login: %d %s", code, body)
	}
}

// The agent's opens are a token bucket; closing and opening again counts.
func TestAgentRate(t *testing.T) {
	ts, _, _ := setup(t)
	ts.burst, ts.tokens, ts.refill = 3, 3, 300*time.Millisecond
	for i := 0; i < 3; i++ {
		if ts.Command([]string{"open", "x@far", "10.0.0.5:2375", "--name", "f"}, io.Discard) != 0 {
			t.Fatalf("open %d refused", i)
		}
		ts.Command([]string{"close", "f"}, io.Discard)
	}
	var out bytes.Buffer
	if ts.Command([]string{"open", "x@far", "10.0.0.5:2375", "--name", "f"}, &out) == 0 || !strings.Contains(out.String(), "at once") {
		t.Fatalf("a fourth open at once: %q", out.String())
	}
	if _, err := ts.Open("me@box", "81", "person", false); err != nil {
		t.Fatalf("the person was limited too: %v", err)
	}
	time.Sleep(350 * time.Millisecond)
	if ts.Command([]string{"open", "x@far", "10.0.0.5:2375", "--name", "f"}, io.Discard) != 0 {
		t.Fatal("no open after the refill")
	}
}

// Targets and remotes that could pass for an option, or are too long.
func TestTargets(t *testing.T) {
	ts, _, _ := setup(t)
	for _, c := range []struct {
		target, remote string
		ok             bool
	}{
		{"box", "80", true}, {"me@box.example", "db:5432", true}, {"a.b_c@h-1", "80", true},
		{"a@-ebash", "80", false}, {"-oProxyCommand=x", "80", false}, {"-a@b", "80", false}, {"a@", "80", false},
		{"@b", "80", false}, {"a@b@c", "80", false}, {"me@" + strings.Repeat("h", 300), "80", false},
		{"me@box", strings.Repeat("h", 300) + ":80", false}, {"me@box", "-x:80", false},
	} {
		_, err := ts.Open(c.target, c.remote, "", false)
		if (err == nil) != c.ok {
			t.Errorf("%.40s %.40s: %v, want ok %v", c.target, c.remote, err, c.ok)
		}
	}
}

// The agent's list and check see only its own tunnels.
func TestAgentSeesItsOwn(t *testing.T) {
	ts, _, _ := setup(t) // the agent's "ui"
	if _, err := ts.Open("me@secret-box", "9000", "private", false); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ts.Command([]string{"list"}, &out)
	if !strings.Contains(out.String(), "ui up") || strings.Contains(out.String(), "secret-box") {
		t.Fatalf("the agent's list: %q", out.String())
	}
	out.Reset()
	if ts.Command([]string{"check", "private"}, &out) == 0 || strings.Contains(out.String(), "up") {
		t.Fatalf("the agent checked the person's tunnel: %q", out.String())
	}
	if ts.Command([]string{"check", "ui"}, io.Discard) != 0 {
		t.Fatal("the agent could not check its own")
	}
	waitState(t, ts, "private", "up")
	if s, err := ts.Check("private"); err != nil || !strings.HasPrefix(s, "up") {
		t.Fatalf("the application's Check: %q %v", s, err)
	}
}
