package sshwire_test

import (
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/desx/bittle/secret"
	"github.com/desx/bittle/shell"
	"github.com/desx/bittle/sshwire"
	"github.com/desx/bittle/tunnel"
)

const known = "/data/known_hosts"

func wire(t *testing.T) (sshwire.Wire, *logs) {
	t.Helper()
	sec, err := secret.New(secret.Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sec.Close() })
	l := &logs{}
	return sshwire.Wire{Secret: sec, KnownHosts: known, Logf: l.printf}, l
}

type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) printf(f string, a ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(f, a...))
	l.mu.Unlock()
}

func (l *logs) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

func TestShellTarget(t *testing.T) {
	w, _ := wire(t)
	chain := []shell.Hop{{Kind: "ssh", Target: "me@gate"}, {Kind: "ssh", Target: "box", Port: "2222"},
		{Kind: "ssh", Target: "jo@[::1]", Port: "x"}, {Kind: "docker", Target: "dev"}, {Kind: "ssh", Target: "far"}}
	tgt := func(user, host string, port, hop, hops int, purpose string) secret.Target {
		return secret.Target{User: user, Host: host, Port: port, Hop: hop, Hops: hops, Purpose: purpose, KnownHosts: known}
	}
	for _, c := range []struct {
		name    string
		hops    []shell.Hop
		hop     int
		purpose string
		want    secret.Target
	}{
		{"user and no port", chain, 1, "run context of session 3", tgt("me", "gate", 22, 1, 3, "run context of session 3")},
		{"no user, a port", chain, 2, "p", tgt("", "box", 2222, 2, 3, "p")},
		{"a port that is no number", chain, 3, "p", tgt("jo", "[::1]", 22, 3, 3, "p")},
		{"one hop", chain[:1], 1, "q", tgt("me", "gate", 22, 1, 1, "q")},
		{"a hop past a container", chain, 5, "p", tgt("", "far", 22, 5, 3, "p")},
	} {
		if got := w.ShellTarget(c.hops, c.hop, c.purpose); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestTunnelTarget(t *testing.T) {
	w, _ := wire(t)
	for in, want := range map[string]secret.Target{
		"me@box":   {User: "me", Host: "box", Port: 22, Hop: 1, Purpose: "a tunnel", KnownHosts: known},
		"box":      {Host: "box", Port: 22, Hop: 1, Purpose: "a tunnel", KnownHosts: known},
		"a@b@c":    {User: "a@b", Host: "c", Port: 22, Hop: 1, Purpose: "a tunnel", KnownHosts: known},
		"me@[::1]": {User: "me", Host: "[::1]", Port: 22, Hop: 1, Purpose: "a tunnel", KnownHosts: known},
	} {
		if got := w.TunnelTarget(in); got != want {
			t.Errorf("%q: %+v, want %+v", in, got, want)
		}
	}
}

// A Wire without a Secret leaves the options as they are.
func TestNoSecret(t *testing.T) {
	var w sshwire.Wire
	if o := w.Shell(shell.Options{Hops: []shell.Hop{{Kind: "ssh", Target: "box"}}}, "x"); o.SSHEnv != nil || o.SSHOptions != nil || o.SSHStarted != nil {
		t.Errorf("shell options: %+v", o)
	}
	if o := w.Tunnel(tunnel.Options{}); o.Askpass != nil || o.SSHFor != nil || o.Started != nil {
		t.Errorf("tunnel options: %+v", o)
	}
}

// has tells whether env holds a variable named k.
func has(env []string, k string) bool {
	return slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, k+"=") })
}

func TestShell(t *testing.T) {
	w, _ := wire(t)
	hops := []shell.Hop{{Kind: "ssh", Target: "me@gate"}, {Kind: "ssh", Target: "box", Port: "2222"}}
	o := w.Shell(shell.Options{Hops: hops, Workdir: "w", Folder: "f"}, "run context of session 3")
	if o.Workdir != "w" || o.Folder != "f" || len(o.Hops) != 2 || o.SSHStarted == nil {
		t.Fatalf("options: %+v", o)
	}
	for hop, alias := range map[int]string{1: "gate", 2: "[box]:2222"} {
		if got, want := o.SSHOptions(hop), secret.SSHOptions(known, w.ShellTarget(hops, hop, "x")); !slices.Equal(got, want) {
			t.Errorf("hop %d: options %q, want %q", hop, got, want)
		}
		if !slices.Contains(o.SSHOptions(hop), "HostKeyAlias="+alias) {
			t.Errorf("hop %d: no HostKeyAlias=%s in %q", hop, alias, o.SSHOptions(hop))
		}
	}
	for hop, token := range map[int]string{1: "BITTLE_ASKPASS_TOKEN", 2: "BITTLE_ASKPASS_TOKEN_2"} {
		env := o.SSHEnv(hop, 2)
		if !has(env, "SSH_ASKPASS") || !has(env, "BITTLE_ASKPASS_SOCKET") || !has(env, token) {
			t.Errorf("hop %d: env %q", hop, env)
		}
	}
}

func TestTunnel(t *testing.T) {
	w, _ := wire(t)
	o := w.Tunnel(tunnel.Options{KnownHosts: "other", Ancestors: []string{"http://a"}})
	if o.KnownHosts != known || len(o.Ancestors) != 1 || o.Started == nil {
		t.Fatalf("options: %+v", o)
	}
	if got, want := o.SSHFor("me@box"), secret.SSHOptions(known, w.TunnelTarget("me@box")); !slices.Equal(got, want) {
		t.Errorf("SSHFor: %q, want %q", got, want)
	}
	if env := o.Askpass("me@box"); !has(env, "SSH_ASKPASS") || !has(env, "BITTLE_ASKPASS_TOKEN") {
		t.Errorf("Askpass: %q", env)
	}
	ts, err := tunnel.New(o)
	if err != nil {
		t.Fatal(err)
	}
	ts.CloseAll()
}

// TestBind: SSHStarted and Started give the pid and the env to secret's
// Bind, which takes a token once, and a failure is logged.
func TestBind(t *testing.T) {
	w, l := wire(t)
	sh := w.Shell(shell.Options{Hops: []shell.Hop{{Kind: "ssh", Target: "me@gate"}}}, "p")
	tu := w.Tunnel(tunnel.Options{})
	for name, c := range map[string]struct {
		env     func() []string
		started func(int, []string) func(bool)
	}{
		"shell":  {func() []string { return sh.SSHEnv(1, 1) }, sh.SSHStarted},
		"tunnel": {func() []string { return tu.Askpass("me@box") }, tu.Started},
	} {
		cmd := exec.Command("sleep", "30")
		if runtime.GOOS == "windows" {
			cmd = exec.Command("ping", "-n", "30", "127.0.0.1")
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid := cmd.Process.Pid
		env := c.env()
		done := c.started(pid, env)
		if done == nil || l.all() != "" {
			t.Fatalf("%s: bind: %q", name, l.all())
		}
		c.started(pid, env) // bound already
		if want := fmt.Sprintf("bind to process %d", pid); !strings.Contains(l.all(), want) {
			t.Errorf("%s: logged %q, want %q", name, l.all(), want)
		}
		done(true)
		cmd.Process.Kill()
		cmd.Wait()
		l.mu.Lock()
		l.lines = nil
		l.mu.Unlock()
	}
	if runtime.GOOS == "linux" {
		// On Linux the pid must be a child of this process: init isn't.
		if done := sh.SSHStarted(1, sh.SSHEnv(1, 1)); done == nil || !strings.Contains(l.all(), "bind to process 1:") {
			t.Errorf("pid 1: logged %q", l.all())
		}
	}
}

func TestLogfDefault(t *testing.T) {
	w, _ := wire(t)
	w.Logf = nil
	if done := w.Bind(0, []string{"BITTLE_ASKPASS_TOKEN=unknown"}); done == nil {
		t.Error("no done")
	}
}
