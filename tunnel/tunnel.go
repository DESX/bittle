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
	KnownHosts string   // the application's own known-hosts file; required
	// Askpass gives the environment for one ssh process, such as SSH_ASKPASS,
	// SSH_ASKPASS_REQUIRE and a one-time token. Nil: ssh runs in batch mode
	// and can ask nothing.
	Askpass func(target string) []string
	// Allowed is what the agent may open without asking the person. An entry
	// "user@host" allows only ports on that far end's own loopback; an entry
	// "user@host HOST:PORT" allows that one remote too. Anything else the far
	// end can reach, such as 169.254.169.254:80, waits for the person.
	Allowed []string
	Dir     string // the folder for the sockets, made 0700; "" is a new temporary one
	Logf    func(format string, args ...any)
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
	auth   bool            // the far end asked for HTTP authentication
	stop   context.CancelFunc
	server *http.Server
}

// Tunnels holds all tunnels of one application.
type Tunnels struct {
	o       Options
	allowed map[string]bool // "target" (its loopback) or "target remote"
	mu      sync.Mutex
	all     map[string]*Tunnel
	next    int // numbers the sockets

	pendingLife time.Duration // a pending tunnel nobody allowed goes after this
}

const (
	maxTunnels = 32
	maxAgent   = 8 // of them asked for by the agent, pending or not
)

var (
	validTarget = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@%-]*$`)
	validHost   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	validName   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)
)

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
	if o.Dir == "" {
		d, err := os.MkdirTemp("", "bittle-tunnel-")
		if err != nil {
			return nil, err
		}
		o.Dir = d
	} else if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(o.Dir, 0o700); err != nil {
		return nil, err
	}
	ts := &Tunnels{o: o, allowed: map[string]bool{}, all: map[string]*Tunnel{}, pendingLife: 10 * time.Minute}
	for _, a := range o.Allowed {
		target, remote, pair := strings.Cut(strings.TrimSpace(a), " ")
		if !validTarget.MatchString(target) {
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
		"-o", "UserKnownHostsFile=" + ts.o.KnownHosts,
		"-o", "ControlPath=none",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "StreamLocalBindUnlink=yes",
	}
	if ts.o.Askpass == nil {
		args = append(args, "-o", "BatchMode=yes")
	}
	args = append(args, ts.o.SSHOptions...)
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
	if !validTarget.MatchString(target) {
		return Tunnel{}, fmt.Errorf("not a target: %q", target)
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
	case ts.all[name] != nil:
		err = fmt.Errorf("a tunnel named %s is open", name)
	case len(ts.all) >= maxTunnels:
		err = fmt.Errorf("%d tunnels are open, the most there can be", maxTunnels)
	case byAgent && agents >= maxAgent:
		err = fmt.Errorf("the agent has %d tunnels open, the most it may; close one first", maxAgent)
	}
	if err != nil {
		ln.Close()
		return Tunnel{}, err
	}
	ts.next++
	t.socket = filepath.Join(ts.o.Dir, strconv.Itoa(ts.next)+".sock")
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
	t.stop = stop
	t.State = "starting"
	go func() {
		wait := time.Second
		for ctx.Err() == nil {
			began := time.Now()
			stderr, err := ts.forward(ctx, t)
			if ctx.Err() != nil {
				return
			}
			why := lastLine(stderr)
			if why == "" && err != nil {
				why = err.Error()
			}
			ts.o.Logf("tunnel %s dropped: %s", t.Name, why)
			fatal := strings.Contains(stderr, "Host key verification failed") ||
				strings.Contains(stderr, "Permission denied")
			ts.set(t, map[bool]string{true: "failed", false: "down"}[fatal], why)
			if fatal { // trying again would loop on a prompt or lock an account
				return
			}
			if time.Since(began) > 30*time.Second {
				wait = time.Second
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

// forward runs one ssh, and marks the tunnel up once its socket is there.
func (ts *Tunnels) forward(ctx context.Context, t *Tunnel) (string, error) {
	os.Remove(t.socket)
	args := ts.Args(t.socket, t.Remote, t.Target)
	var stderr bytes.Buffer
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
			}
			if _, err := os.Stat(t.socket); err == nil {
				ts.set(t, "up", "")
				return
			}
		}
	}()
	f := ts.o.Forward
	if f == nil {
		f = ts.ssh
	}
	err := f(ctx, t.socket, args, ts.env(t.Target), &stderr)
	b := stderr.Bytes()
	return string(b[max(0, len(b)-2000):]), err
}

func (ts *Tunnels) ssh(ctx context.Context, socket string, args, env []string, stderr *bytes.Buffer) error {
	cmd := exec.CommandContext(ctx, ts.o.SSH, args...)
	cmd.Env = env
	cmd.Stderr = stderr // ssh's own messages; a secret never passes here
	cmd.WaitDelay = 2 * time.Second
	return cmd.Run()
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

func (ts *Tunnels) end(t *Tunnel) {
	ts.mu.Lock()
	if ts.all[t.Name] == t {
		delete(ts.all, t.Name)
	}
	t.State = "closed"
	ts.mu.Unlock()
	if t.stop != nil {
		t.stop()
	}
	t.server.Close()
	os.Remove(t.socket)
}

// CloseAll ends every tunnel.
func (ts *Tunnels) CloseAll() {
	ts.mu.Lock()
	all := make([]*Tunnel, 0, len(ts.all))
	for _, t := range ts.all {
		all = append(all, t)
	}
	ts.mu.Unlock()
	for _, t := range all {
		ts.end(t)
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
func (ts *Tunnels) Check(name string) (string, error) {
	ts.mu.Lock()
	t := ts.all[name]
	ts.mu.Unlock()
	if t == nil {
		return "", fmt.Errorf("no tunnel %s", name)
	}
	c, err := net.DialTimeout("unix", t.socket, 3*time.Second)
	if err != nil {
		return "", fmt.Errorf("%s: the socket takes no connection", t.State)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "HEAD / HTTP/1.0\r\nHost: %s\r\n\r\n", t.Remote)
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
