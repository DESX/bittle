// Package tunnel opens and keeps SSH tunnels to web UIs at a far end, and
// serves each one from its own origin: its own host name, loopback port and
// token. An agent asks for tunnels through prefix commands; a person opens,
// approves and closes them through Handler and the tunnels.js widget.
package tunnel

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Options are what the application decides.
type Options struct {
	SSH        string   // the ssh program; "" is "ssh"
	SSHOptions []string // more options, before the target, such as "-p", "2222"
	// SSHFor gives more options for one target, after SSHOptions, such as
	// secret.SSHOptions with the target's own HostKeyAlias. Nil: none.
	SSHFor     func(target string) []string
	KnownHosts string // the application's own known-hosts file; required
	// Askpass gives the environment for one ssh process, such as SSH_ASKPASS,
	// SSH_ASKPASS_REQUIRE and a one-time token. Nil: ssh runs in batch mode
	// and can ask nothing.
	Askpass func(target string) []string
	// Started, if set, is told the pid of each ssh started with Askpass's
	// environment, so the application can tie its tokens to that process
	// (secret's Bind, which on Linux refuses an askpass of an unbound token).
	// The function it returns is called once, when that ssh has ended.
	Started func(pid int, env []string) (done func(ok bool))
	// Allowed is what the agent may open without asking the person. An entry
	// "user@host" allows only ports on that far end's own loopback; an entry
	// "user@host HOST:PORT" allows that one remote too. Anything else the far
	// end can reach, such as 169.254.169.254:80, waits for the person.
	Allowed []string
	// Ancestors are the origins that may show a tunnel in a frame: the
	// application's own, as the browser reaches it, such as
	// "http://127.0.0.1:7717" (and "http://localhost:7717" if that is used
	// too). Each tunnel's answers carry them as frame-ancestors; empty, no
	// other page may frame a tunnel, and it opens in a tab.
	Ancestors []string
	Dir       string // the folder for the sockets, made 0700; "" is a new temporary one
	Logf      func(format string, args ...any)
	// Forward keeps the forward up until ctx ends or it fails. Nil runs ssh;
	// tests put a fake here that serves on the socket itself.
	Forward func(ctx context.Context, socket string, args, env []string, stderr *bytes.Buffer) error
}

// Tunnel is one tunnel, as List shows it.
type Tunnel struct {
	ID      string `json:"id"` // new for every Open, never reused
	Name    string `json:"name"`
	Target  string `json:"target"` // user@host
	Remote  string `json:"remote"` // host:port at the far end
	State   string `json:"state"`  // pending, starting, up, down, failed
	Error   string `json:"error,omitempty"`
	Origin  string `json:"origin"`
	ByAgent bool   `json:"by_agent"`

	socket string
	host   string // t-RANDOM.localhost:PORT
	cookie string // the value of the login cookie
	codes  map[string]time.Time
	far    map[string]bool // names of cookies the far end set
	stop   context.CancelFunc
	done   chan struct{} // closed once the forward has stopped for good
	run    int           // numbers the forward's runs
	server *http.Server
}

// Tunnels holds all tunnels of one application.
type Tunnels struct {
	o       Options
	allowed map[string]bool // "target" (its loopback) or "target remote"
	mu      sync.Mutex
	all     map[string]*Tunnel
	next    int // numbers the sockets

	tmp    bool // Dir is the module's own, removed by CloseAll
	closed bool // CloseAll was called

	pendingLife time.Duration // a pending tunnel nobody allowed goes after this
	retry       time.Duration // the first wait before a forward is tried again

	csp string // what every answer of a tunnel carries

	// The agent's opens, a token bucket: it holds at most burst, and one
	// more comes every refill. A close and an open again count as an open.
	burst, tokens float64
	refill        time.Duration
	filled        time.Time
}

const (
	maxDir     = 80 // leaves room for "/NNNNNNNNNN.sock" in a socket's path
	maxTunnels = 32
	maxAgent   = 8 // of them asked for by the agent, pending or not
	maxLen     = 255
	agentBurst = 4                // opens the agent may make at once
	agentEvery = 15 * time.Second // and then one more each
)

var (
	validUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.%-]*$`)
	validHost = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	validName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
)

// validTarget is true for "host" or "user@host", each of which starts with a
// letter, digit or underscore, so neither can pass for an option.
func validTarget(target string) bool {
	user, host, hasUser := strings.Cut(target, "@")
	if !hasUser {
		user, host = "", user
	}
	return len(target) <= maxLen && validHost.MatchString(host) && (!hasUser || validUser.MatchString(user))
}

// New makes the socket folder; it opens no tunnel.
func New(o Options) (*Tunnels, error) {
	if o.KnownHosts == "" && o.Forward == nil {
		return nil, errors.New("tunnel: Options.KnownHosts is required")
	}
	if o.SSH == "" {
		o.SSH = "ssh"
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	tmp := o.Dir == ""
	if tmp {
		d, err := os.MkdirTemp("", "bittle-tunnel-")
		if err != nil {
			return nil, err
		}
		o.Dir = d
	}
	d, err := filepath.Abs(o.Dir)
	switch {
	case err != nil:
		return nil, err
	case strings.Contains(d, ":"): // ssh's -L would split the socket's path there
		err = fmt.Errorf("tunnel: Options.Dir %q has a colon", d)
	case len(d) > maxDir: // a unix socket's path has room for 104 bytes on some systems
		err = fmt.Errorf("tunnel: Options.Dir %q is longer than %d bytes", d, maxDir)
	}
	if err != nil {
		if tmp {
			os.Remove(o.Dir)
		}
		return nil, err
	}
	o.Dir = d
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(o.Dir, 0o700); err != nil {
		return nil, err
	}
	ts := &Tunnels{o: o, allowed: map[string]bool{}, all: map[string]*Tunnel{}, pendingLife: 10 * time.Minute,
		retry: time.Second, tmp: tmp, burst: agentBurst, tokens: agentBurst, refill: agentEvery, filled: time.Now(),
		csp: csp(o.Ancestors)}
	for _, a := range o.Allowed {
		target, remote, pair := strings.Cut(strings.TrimSpace(a), " ")
		if !validTarget(target) {
			return nil, fmt.Errorf("tunnel: Options.Allowed: not a target: %q", a)
		}
		if pair {
			r, err := remoteOf(strings.TrimSpace(remote))
			if err != nil {
				return nil, fmt.Errorf("tunnel: Options.Allowed: %v", err)
			}
			target += " " + r
		}
		ts.allowed[target] = true
	}
	return ts, nil
}

// remoteOf checks "host:port", and makes a bare port one on the far end's
// own localhost.
func remoteOf(remote string) (string, error) {
	if len(remote) > maxLen {
		return "", fmt.Errorf("not host:port: %d bytes", len(remote))
	}
	if !strings.Contains(remote, ":") {
		remote = "localhost:" + remote
	}
	h, p, err := net.SplitHostPort(remote)
	port, _ := strconv.Atoi(p)
	if err != nil || !validHost.MatchString(h) || port < 1 || port > 65535 || strconv.Itoa(port) != p {
		return "", fmt.Errorf("not host:port: %q", remote)
	}
	return remote, nil
}

// Args are ssh's arguments for one forward.
func (ts *Tunnels) Args(socket, remote, target string) []string {
	args := []string{"-N",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "StrictHostKeyChecking=ask",
		"-o", `UserKnownHostsFile="` + ts.o.KnownHosts + `"`, // ssh splits it at spaces otherwise
		"-o", "ControlPath=none",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "StreamLocalBindUnlink=yes",
	}
	if ts.o.Askpass == nil {
		args = append(args, "-o", "BatchMode=yes")
	}
	args = append(args, ts.o.SSHOptions...)
	if ts.o.SSHFor != nil {
		args = append(args, ts.o.SSHFor(target)...)
	}
	return append(args, "-L", socket+":"+remote, "--", target)
}

func (ts *Tunnels) env(target string) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	if ts.o.Askpass != nil {
		env = append(env, ts.o.Askpass(target)...)
	}
	return env
}

// Open adds a tunnel to remote ("host:port", or a port on the far end's
// localhost) through target. A tunnel the agent asks for that Allowed does
// not cover waits as pending until Approve.
func (ts *Tunnels) Open(target, remote, name string, byAgent bool) (Tunnel, error) {
	if !validTarget(target) {
		return Tunnel{}, fmt.Errorf("not a target: %.80q", target)
	}
	remote, err := remoteOf(remote)
	if err != nil {
		return Tunnel{}, err
	}
	if name == "" {
		_, p, _ := net.SplitHostPort(remote)
		name = strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(target+"-"+p), "-"), "-")
	}
	if !validName.MatchString(name) {
		return Tunnel{}, fmt.Errorf("not a name: %q (a-z, 0-9 and -)", name)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return Tunnel{}, err
	}
	t := &Tunnel{ID: random(32), Name: name, Target: target, Remote: remote, ByAgent: byAgent, State: "pending",
		cookie: random(64), codes: map[string]time.Time{}, far: map[string]bool{}}
	t.host = fmt.Sprintf("t-%s.localhost:%d", random(8), ln.Addr().(*net.TCPAddr).Port)
	t.Origin = "http://" + t.host

	ts.mu.Lock()
	defer ts.mu.Unlock()
	agents := 0
	for _, o := range ts.all {
		if o.ByAgent {
			agents++
		}
	}
	switch {
	case ts.closed:
		err = errors.New("the tunnels are closed")
	case ts.all[name] != nil:
		err = fmt.Errorf("a tunnel named %s is open", name)
	case len(ts.all) >= maxTunnels:
		err = fmt.Errorf("%d tunnels are open, the most there can be", maxTunnels)
	case byAgent && agents >= maxAgent:
		err = fmt.Errorf("the agent has %d tunnels open, the most it may; close one first", maxAgent)
	case byAgent && !ts.take():
		err = fmt.Errorf("the agent opens at most %.0f tunnels at once, then one every %v; try again later", ts.burst, ts.refill)
	}
	if err != nil {
		ln.Close()
		return Tunnel{}, err
	}
	ts.next++
	t.socket = filepath.Join(ts.o.Dir, strconv.Itoa(ts.next)+".sock")
	if len(t.socket) > 103 {
		ln.Close()
		return Tunnel{}, fmt.Errorf("the socket's path is too long: %s", t.socket)
	}
	t.server = &http.Server{Handler: ts.proxy(t), ReadHeaderTimeout: 10 * time.Second, ErrorLog: quiet}
	go t.server.Serve(ln)
	ts.all[name] = t
	if !byAgent || ts.allows(target, remote) {
		ts.start(t)
	} else {
		time.AfterFunc(ts.pendingLife, func() { ts.expire(t) })
	}
	return t.view(), nil
}

// take spends one of the agent's opens, if it has one. ts.mu is held.
func (ts *Tunnels) take() bool {
	now := time.Now()
	ts.tokens = min(ts.burst, ts.tokens+float64(now.Sub(ts.filled))/float64(ts.refill))
	ts.filled = now
	if ts.tokens < 1 {
		return false
	}
	ts.tokens--
	return true
}

// allows is true for a pair that Allowed names, or for the far end's own
// loopback through a target it names.
func (ts *Tunnels) allows(target, remote string) bool {
	h, _, _ := net.SplitHostPort(remote)
	return ts.allowed[target+" "+remote] || ts.allowed[target] && (h == "localhost" || h == "127.0.0.1")
}

// expire ends a tunnel that is still pending: nobody said yes in time.
func (ts *Tunnels) expire(t *Tunnel) {
	ts.mu.Lock()
	pending := ts.all[t.Name] == t && t.State == "pending"
	ts.mu.Unlock()
	if pending {
		ts.o.Logf("tunnel %s: nobody allowed it in %v; closed", t.Name, ts.pendingLife)
		ts.end(t)
	}
}

// Ref names a tunnel as the person saw it: its ID, and the target and remote
// shown with it. A name alone would let the agent close a tunnel and open
// another under that name between what the person sees and what they click.
type Ref struct {
	ID     string `json:"id"`
	Target string `json:"target"`
	Remote string `json:"remote"`
}

// find is the tunnel r names, if it is still the one the person saw. ts.mu is held.
func (ts *Tunnels) find(r Ref) (*Tunnel, error) {
	for _, t := range ts.all {
		if r.ID != "" && t.ID == r.ID {
			if t.Target != r.Target || t.Remote != r.Remote {
				return nil, fmt.Errorf("tunnel %s goes to %s %s, not to what was shown", t.Name, t.Target, t.Remote)
			}
			return t, nil
		}
	}
	return nil, errors.New("that tunnel is gone; it was closed or replaced")
}

// Approve lets a pending tunnel start: only the person's door calls it.
func (ts *Tunnels) Approve(r Ref) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, err := ts.find(r)
	if err != nil {
		return err
	}
	if t.State != "pending" {
		return fmt.Errorf("tunnel %s is not pending", t.Name)
	}
	ts.start(t)
	return nil
}

// start runs the forward and brings it back when it drops. ts.mu is held.
func (ts *Tunnels) start(t *Tunnel) {
	ctx, stop := context.WithCancel(context.Background())
	t.stop, t.done = stop, make(chan struct{})
	t.State = "starting"
	go func() {
		defer close(t.done)
		wait, tries := ts.retry, 0 // tries: runs in a row that never came up
		for {
			began := time.Now()
			stderr, wasUp, err := ts.forward(ctx, t)
			if ctx.Err() != nil {
				return
			}
			why := lastLine(stderr)
			if why == "" && err != nil {
				why = err.Error()
			}
			if wasUp {
				tries = 0
			} else {
				tries++
			}
			ts.o.Logf("tunnel %s dropped: %s", t.Name, why)
			if stop := ts.fatal(stderr, wasUp, tries); stop != "" {
				ts.set(t, "failed", why+" ("+stop+"; not tried again)")
				return
			}
			ts.set(t, "down", why)
			if time.Since(began) > 30*time.Second {
				wait = ts.retry
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(wait*2, time.Minute)
			ts.set(t, "starting", why)
		}
	}()
}

// maxTries is how often a tunnel that never came up is started.
const maxTries = 5

// fatal says why a run that ended must not be tried again, or "". Trying
// again after a refused login or a changed host key would lock an account or
// loop on a prompt; so would trying again after ssh may have asked the person
// something, unless it plainly never reached the login.
func (ts *Tunnels) fatal(stderr string, wasUp bool, tries int) string {
	switch {
	case strings.Contains(stderr, "Host key verification failed"), strings.Contains(stderr, "Permission denied"):
		return "refused"
	case wasUp:
		return ""
	case ts.o.Askpass != nil && !beforeLogin(stderr):
		return "it stopped before the forward was up, perhaps after asking for a login"
	case tries >= maxTries:
		return fmt.Sprintf("not up after %d tries", tries)
	}
	return ""
}

// beforeLogin is true for ssh's messages from before any login question.
func beforeLogin(stderr string) bool {
	for _, m := range []string{"ssh: connect to host ", "ssh: Could not resolve hostname",
		"kex_exchange_identification:", "Connection timed out during banner exchange"} {
		if strings.Contains(stderr, m) {
			return true
		}
	}
	return false
}

// forward runs one ssh, and marks the tunnel up once its socket is there. It
// says whether it was up. Each run has its number, so a run that ended can't
// mark the tunnel up after the fact.
func (ts *Tunnels) forward(ctx context.Context, t *Tunnel) (string, bool, error) {
	os.Remove(t.socket)
	ts.mu.Lock()
	t.run++
	run := t.run
	ts.mu.Unlock()
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
			}
			if _, err := os.Stat(t.socket); err == nil {
				ts.mu.Lock()
				if t.run == run && t.State == "starting" {
					t.State, t.Error = "up", ""
				}
				ts.mu.Unlock()
				return
			}
		}
	}()
	f := ts.o.Forward
	if f == nil {
		f = ts.ssh
	}
	var stderr bytes.Buffer
	err := f(ctx, t.socket, ts.Args(t.socket, t.Remote, t.Target), ts.env(t.Target), &stderr)
	close(done)
	ts.mu.Lock()
	t.run++ // this run is over
	wasUp := t.State == "up"
	ts.mu.Unlock()
	b := stderr.Bytes()
	return string(b[max(0, len(b)-2000):]), wasUp, err
}

func (ts *Tunnels) ssh(ctx context.Context, socket string, args, env []string, stderr *bytes.Buffer) error {
	cmd := exec.CommandContext(ctx, ts.o.SSH, args...)
	cmd.Env = env
	cmd.Stderr = stderr // ssh's own messages; a secret never passes here
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return err
	}
	done := func(bool) {}
	if ts.o.Started != nil && ts.o.Askpass != nil {
		if d := ts.o.Started(cmd.Process.Pid, env); d != nil {
			done = d
		}
	}
	err := cmd.Wait()
	done(err == nil)
	return err
}

func (ts *Tunnels) set(t *Tunnel, state, why string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if t.State != "closed" {
		t.State, t.Error = state, why
	}
}

// Close ends the tunnel the person saw, pending or not.
func (ts *Tunnels) Close(r Ref) error {
	ts.mu.Lock()
	t, err := ts.find(r)
	ts.mu.Unlock()
	if err != nil {
		return err
	}
	ts.end(t)
	return nil
}

// closeByAgent ends a tunnel the agent opened, and no other.
func (ts *Tunnels) closeByAgent(name string) error {
	ts.mu.Lock()
	t := ts.all[name]
	ts.mu.Unlock()
	if t == nil || !t.ByAgent {
		return fmt.Errorf("no tunnel %s that the agent opened", name)
	}
	ts.end(t)
	return nil
}

// end stops a tunnel, and removes its socket once ssh is gone.
func (ts *Tunnels) end(t *Tunnel) {
	ts.mu.Lock()
	if ts.all[t.Name] == t {
		delete(ts.all, t.Name)
	}
	t.State = "closed"
	stop, done := t.stop, t.done
	ts.mu.Unlock()
	t.server.Close()
	if stop != nil {
		stop()
		select { // ssh is killed, and waited for at most 2 s more (WaitDelay)
		case <-done:
		case <-time.After(10 * time.Second):
			ts.o.Logf("tunnel %s: its forward did not stop", t.Name)
		}
	}
	os.Remove(t.socket)
}

// CloseAll ends every tunnel, and no more can be opened. It removes the
// socket folder if the module made it.
func (ts *Tunnels) CloseAll() {
	ts.mu.Lock()
	ts.closed = true
	all := make([]*Tunnel, 0, len(ts.all))
	for _, t := range ts.all {
		all = append(all, t)
	}
	ts.mu.Unlock()
	for _, t := range all {
		ts.end(t)
	}
	if ts.tmp {
		os.RemoveAll(ts.o.Dir)
	}
}

// List is every tunnel, by name.
func (ts *Tunnels) List() []Tunnel {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	list := make([]Tunnel, 0, len(ts.all))
	for _, t := range ts.all {
		list = append(list, t.view())
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

// view is what may leave the module: no token, code or socket.
func (t *Tunnel) view() Tunnel {
	return Tunnel{ID: t.ID, Name: t.Name, Target: t.Target, Remote: t.Remote, State: t.State,
		Error: t.Error, Origin: t.Origin, ByAgent: t.ByAgent}
}

// Origins are the tunnels' origins, for the application's frame-src.
func (ts *Tunnels) Origins() []string {
	var o []string
	for _, t := range ts.List() {
		o = append(o, t.Origin)
	}
	return o
}

// Check says whether the socket takes a connection, and whether HTTP answers.
func (ts *Tunnels) Check(name string) (string, error) { return ts.check(name, false) }

// check is Check; byAgent only for a tunnel the agent opened.
func (ts *Tunnels) check(name string, byAgent bool) (string, error) {
	ts.mu.Lock()
	t := ts.all[name]
	if t != nil && byAgent && !t.ByAgent {
		t = nil
	}
	var state, socket, remote string
	if t != nil {
		state, socket, remote = t.State, t.socket, t.Remote
	}
	ts.mu.Unlock()
	if t == nil && byAgent {
		return "", fmt.Errorf("no tunnel %s that the agent opened", name)
	}
	if t == nil {
		return "", fmt.Errorf("no tunnel %s", name)
	}
	c, err := net.DialTimeout("unix", socket, 3*time.Second)
	if err != nil {
		return "", fmt.Errorf("%s: the socket takes no connection", state)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "HEAD / HTTP/1.0\r\nHost: %s\r\n\r\n", remote)
	line := make([]byte, 64)
	n, _ := c.Read(line)
	status := strings.SplitN(string(line[:n]), "\r\n", 2)[0]
	if !strings.HasPrefix(status, "HTTP/") {
		return "up: the socket takes a connection, but no HTTP answers", nil
	}
	return "up: HTTP answers: " + status, nil
}

// Login gives a one-time link for the person, valid for two minutes, that
// sets the tunnel's cookie in their browser.
func (ts *Tunnels) Login(r Ref) (string, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, err := ts.find(r)
	if err != nil {
		return "", err
	}
	if t.State == "pending" {
		return "", fmt.Errorf("tunnel %s waits for a yes", t.Name)
	}
	code := random(64)
	now := time.Now()
	for c, at := range t.codes {
		if now.Sub(at) > 2*time.Minute {
			delete(t.codes, c)
		}
	}
	t.codes[code] = now
	return t.Origin + loginPath + "?code=" + code, nil
}

func random(n int) string {
	b := make([]byte, n/2)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the system has no randomness: nothing is safe
	}
	return hex.EncodeToString(b)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
