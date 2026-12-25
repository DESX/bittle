//go:build unix

package secret

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The askpass gives ssh only what follows the server's "ok": any other
// reply, such as a refusal, gives ssh nothing and fails.
func TestAskpassNeedsOK(t *testing.T) {
	for _, c := range []struct {
		reply string
		ok    bool
	}{
		{"ok\npw", true},
		{"no\npw", false},
		{"OK\npw", false},
		{"okXpw", false},
		{"ok\n", true}, // an empty answer: ssh reads an empty line
		{"ok", false},
	} {
		path := filepath.Join(t.TempDir(), "s")
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			conn.Write([]byte("+"))
			var in call
			json.NewDecoder(conn).Decode(&in)
			conn.Write([]byte(c.reply))
		}()
		var out bytes.Buffer
		got := askpass(path, "tok", "Password: ", &out, nil)
		l.Close()
		if got != c.ok || !c.ok && out.Len() > 0 {
			t.Errorf("reply %q: %v, gave ssh %q", c.reply, got, out.String())
		}
	}
}

// Tokens bound together do not expire while one of them asks, however long
// the person takes; once none asks, their shared life counts.
func TestBoundTokensLiveWhileOneAsks(t *testing.T) {
	now := time.Now()
	past, later := now.Add(-time.Second), now.Add(time.Second)
	for i, c := range []struct {
		t       ticket
		expired bool
	}{
		{ticket{until: past}, true},
		{ticket{until: later}, false},
		{ticket{until: later, bind: &binding{until: past}}, true},
		{ticket{until: past, bind: &binding{until: later}}, false},
		{ticket{until: past, bind: &binding{until: past, busy: 1}}, false}, // a hop of its chain asks
	} {
		if got := c.t.expired(now); got != c.expired {
			t.Errorf("case %d: expired %v, want %v", i, got, c.expired)
		}
	}
}

// While a token's host-key question waits, a second question with that
// token is refused at once, and the token still serves ssh's next one.
func TestSecondQuestionWhileOneWaits(t *testing.T) {
	r := newRig(t)
	env, done := r.Env(Target{User: "hal", Host: "127.0.0.1"})
	defer done(false)
	fifo, status := filepath.Join(r.dir, "go-on"), filepath.Join(r.dir, "status")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	second := func() string { b, _ := os.ReadFile(status); return string(b) }
	// The second askpass starts only once the test has seen the first question.
	cmd, out, _ := r.start(env, true, "/bin/sh", "-c",
		`"$SSH_ASKPASS" "$1" >/dev/null & read x < "$2"; "$SSH_ASKPASS" "Password: "; echo "second $?" > "$3"; wait $!; "$SSH_ASKPASS" "Password: "`,
		"sh", unknownKey, fifo, status)
	q := r.waiting()
	if q.Kind != KindHostKey {
		t.Fatalf("question %+v", q)
	}
	os.WriteFile(fifo, []byte("\n"), 0o600)
	for end := time.Now().Add(5 * time.Second); !strings.Contains(second(), "\n") && len(r.Pending()) < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the second askpass neither ended nor asked; logs: %s", r.logText())
		}
	}
	if p := r.Pending(); len(p) != 1 || second() != "second 1\n" || !strings.Contains(r.logText(), "a second question while one waits") {
		t.Fatalf("%d questions wait, the second askpass: %q; logs: %s", len(p), second(), r.logText())
	}
	r.post("/accept", q.ID, "")
	q = r.waiting()
	r.post("/answer", q.ID, "pw")
	if err := cmd.Wait(); err != nil || out.String() != "pw\n" {
		t.Fatalf("%v: ssh read %q; logs: %s", err, out, r.logText())
	}
}

// A bound token whose life is over is refused when it asks, even before the
// reaper has taken it away.
func TestExpiredTokenRefused(t *testing.T) {
	r := newRig(t, func(o *Options) { o.TokenLife = time.Hour }) // the reaper looks only every 10 s
	env, done := r.Env(Target{User: "ivy", Host: "127.0.0.1"})
	defer done(false)
	fifo := filepath.Join(r.dir, "go-on")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd, out, _ := r.start(env, true, "/bin/sh", "-c", `read x < "$1"; "$SSH_ASKPASS" "Password: "`, "sh", fifo)
	r.Server.mu.Lock()
	tk := r.tickets[envValue(env, tokenEnv)]
	if tk != nil && tk.bind != nil {
		tk.bind.until = time.Now().Add(-time.Second)
	}
	r.Server.mu.Unlock()
	if tk == nil || tk.bind == nil {
		t.Fatal("the token is not bound")
	}
	os.WriteFile(fifo, []byte("\n"), 0o600)
	if err := r.endsUnasked(cmd); err == nil || out.Len() > 0 || !strings.Contains(r.logText(), "an expired token") {
		t.Fatalf("an expired token asked: %v %q; logs: %s", err, out, r.logText())
	}
}

// endsUnasked waits for cmd's end, and fails if a question comes first.
func (r *rig) endsUnasked(cmd *exec.Cmd) error {
	r.t.Helper()
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		select {
		case err := <-ended:
			return err
		default:
		}
		if q := r.Pending(); len(q) > 0 || time.Now().After(end) {
			cmd.Process.Kill()
			r.t.Fatalf("a question came (%+v), or the program did not end; logs: %s", q, r.logText())
		}
	}
}

// A token serves one secret: ssh's second password prompt with it is refused.
func TestOneSecretPerToken(t *testing.T) {
	r := newRig(t)
	env, done := r.Env(Target{User: "jo", Host: "127.0.0.1"})
	defer done(false)
	fifo := filepath.Join(r.dir, "go-on")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd, out, _ := r.start(env, true, "/bin/sh", "-c", `"$SSH_ASKPASS" "Password: "; read x < "$1"; "$SSH_ASKPASS" "Password: "`, "sh", fifo)
	r.post("/answer", r.waiting().ID, "pw")
	for end := time.Now().Add(5 * time.Second); len(r.Pending()) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the answered question still waits")
		}
	}
	os.WriteFile(fifo, []byte("\n"), 0o600)
	if err := r.endsUnasked(cmd); err == nil || out.String() != "pw\n" {
		t.Fatalf("a token served a second secret: %v %q; logs: %s", err, out, r.logText())
	}
}

// A token is bound once: Bind of a bound token to another ssh is refused,
// and the token stays with the first.
func TestBoundOnce(t *testing.T) {
	r := newRig(t)
	env, done := r.Env(Target{User: "kim", Host: "127.0.0.1"})
	defer done(false)
	fifo := filepath.Join(r.dir, "go-on")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	first, out, _ := r.start(env, true, "/bin/sh", "-c", `read x < "$1"; "$SSH_ASKPASS" "Password: "`, "sh", fifo)
	other, _, _ := r.start(env, false, "sleep", "30")
	defer func() { other.Process.Kill(); other.Wait() }()
	// On its own goroutine: a Bind that panics holding the server's lock
	// ends the test binary at once, where on the test's it would hang in
	// the cleanup.
	again := make(chan error, 1)
	go func() { _, err := r.Bind(env, other.Process.Pid); again <- err }()
	if err := <-again; err == nil || !strings.Contains(err.Error(), "bound already") {
		t.Errorf("a bound token was bound again: %v", err)
	}
	os.WriteFile(fifo, []byte("\n"), 0o600)
	ended := make(chan error, 1)
	go func() { ended <- first.Wait() }()
	for end := time.Now().Add(5 * time.Second); len(r.Pending()) == 0; time.Sleep(5 * time.Millisecond) {
		select {
		case err := <-ended:
			t.Fatalf("the first ssh was refused: %v; logs: %s", err, r.logText())
		default:
		}
		if time.Now().After(end) {
			first.Process.Kill()
			t.Fatalf("no question for the first ssh; logs: %s", r.logText())
		}
	}
	r.post("/answer", r.waiting().ID, "pw")
	if err := <-ended; err != nil || out.String() != "pw\n" {
		t.Errorf("the first ssh: %v %q; logs: %s", err, out, r.logText())
	}
}

// Again counts the same target's questions of the last hour, not older ones.
func TestAgainCountsTheLastHour(t *testing.T) {
	r := newRig(t)
	target := Target{User: "lee", Host: "127.0.0.1"}
	now := time.Now()
	r.Server.mu.Lock()
	r.asked[fmt.Sprintf("%s %+v", KindSecret, target)] = []time.Time{now.Add(-2 * time.Hour), now.Add(-30 * time.Minute)}
	r.Server.mu.Unlock()
	env, done := r.Env(target)
	defer done(false)
	cmd, _, _ := r.fakeSSH(env, "Password: ")
	q := r.waiting()
	r.post("/cancel", q.ID, "")
	cmd.Wait()
	if q.Again != 1 {
		t.Errorf("Again is %d, want 1: the question of half an hour ago", q.Again)
	}
}
