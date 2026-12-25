package secret

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary is its own askpass program, as an application is.
func TestMain(m *testing.M) {
	Main()
	os.Exit(m.Run())
}

// rig is a Server whose logs and events the test can search.
type rig struct {
	*Server
	t      *testing.T
	dir    string
	tmp    string // TMPDIR while the test runs
	http   http.Handler
	mu     sync.Mutex
	logs   bytes.Buffer
	events []Event
}

// newRig points TMPDIR at a folder of the test's own, so that the server,
// ssh and sshd write there and noLeak searches only that.
func newRig(t *testing.T, opts ...func(*Options)) *rig {
	r := &rig{t: t, dir: t.TempDir()}
	r.tmp = t.TempDir()
	t.Setenv("TMPDIR", r.tmp)
	o := Options{Timeout: 5 * time.Second,
		Logf: func(f string, a ...any) {
			r.mu.Lock()
			fmt.Fprintf(&r.logs, f+"\n", a...)
			r.mu.Unlock()
		},
		Events: func(e Event) {
			r.mu.Lock()
			r.events = append(r.events, e)
			r.mu.Unlock()
		}}
	for _, f := range opts {
		f(&o)
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r.Server, r.http = s, s.Handler()
	return r
}

// waiting returns the one question that waits, once it does.
func (r *rig) waiting() Question {
	for i := 0; i < 500; i++ {
		if p := r.Pending(); len(p) > 0 {
			return p[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Helper()
	r.t.Fatalf("no question came; logs: %s", r.logText())
	return Question{}
}

func (r *rig) logText() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.logs.String()
}

func (r *rig) post(path, id, body string) int {
	req := httptest.NewRequest("POST", path+"?id="+id, strings.NewReader(body))
	req.Header.Set("X-Bittle", "1")
	w := httptest.NewRecorder()
	r.http.ServeHTTP(w, req)
	return w.Code
}

// fakeSSH runs a shell script that, as ssh would, calls askpass with each
// prompt in turn, all in one process, and binds env to that process. A
// prompt "@sleep N" sleeps instead. It returns what ssh would read, and its
// stderr; it exits with the last askpass's code.
func (r *rig) fakeSSH(env []string, prompts ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	return r.fakeChain(env, 1, true, prompts...)
}

// fakeChain is fakeSSH under hops-1 more shells, each started by the one
// before, as the ssh processes of a chain are, bound to the outermost if
// bind. A Bind that fails is only logged, as for a used token.
func (r *rig) fakeChain(env []string, hops int, bind bool, prompts ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	args := append([]string{r.script()}, prompts...)
	for i := 1; i < hops; i++ {
		args = append([]string{"-c", `"$0" "$@"; exit $?`, "/bin/sh"}, args...)
	}
	return r.start(env, bind, "/bin/sh", args...)
}

// script writes fakeSSH's script.
func (r *rig) script() string {
	script := filepath.Join(r.t.TempDir(), "ssh")
	os.WriteFile(script, []byte("#!/bin/sh\ncode=0\nfor p in \"$@\"; do\n"+
		"  case $p in \"@sleep \"*) sleep \"${p#@sleep }\"; continue;; esac\n"+
		"  \"$SSH_ASKPASS\" \"$p\"; code=$?; echo \"askpass ended: $code\" >&2\ndone\nexit $code\n"), 0o700)
	return script
}

// start starts a fake ssh with env, and binds env to it if bind.
func (r *rig) start(env []string, bind bool, name string, args ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	if bind {
		if _, err := r.Bind(env, cmd.Process.Pid); err != nil {
			r.t.Log(err)
		}
	}
	return cmd, &out, &errs
}

func randomSecret() string {
	b := make([]byte, 12)
	rand.Read(b)
	return "pw-" + hex.EncodeToString(b)
}

// noLeak searches the logs, the events, the environment, the test's own
// folders and the given texts for the secret. Files are searched in pieces,
// and only their first 64 MiB, so a big file costs no memory.
func (r *rig) noLeak(secret string, more map[string]string) {
	r.t.Helper()
	r.mu.Lock()
	ev, _ := json.Marshal(r.events)
	where := map[string]string{"logs": r.logs.String(), "events": string(ev),
		"environment": strings.Join(os.Environ(), "\n")}
	r.mu.Unlock()
	for k, v := range more {
		where[k] = v
	}
	for k, v := range where {
		if strings.Contains(v, secret) {
			r.t.Errorf("the secret is in %s", k)
		}
	}
	for _, root := range []string{r.dir, r.tmp, r.Server.dir} {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() && fileHas(p, []byte(secret)) {
				r.t.Errorf("the secret is in %s", p)
			}
			return nil
		})
	}
}

// fileHas searches the first 64 MiB of a file, 64 KiB at a time.
func fileHas(path string, s []byte) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	in := io.LimitReader(f, 64<<20)
	buf := make([]byte, len(s)-1+64<<10)
	kept := 0 // the end of the last piece, so a match across pieces is found
	for {
		n, err := in.Read(buf[kept:])
		if bytes.Contains(buf[:kept+n], s) {
			return true
		}
		if err != nil {
			return false
		}
		if kept+n >= len(s)-1 {
			copy(buf, buf[kept+n-(len(s)-1):kept+n])
			kept = len(s) - 1
		} else {
			kept += n
		}
	}
}

func TestSecretGoesOnlyToSSH(t *testing.T) {
	r := newRig(t)
	secret := randomSecret()
	target := Target{User: "alice", Host: "127.0.0.1", Port: 2222, Hop: 1, Purpose: "a test"}
	env, done := r.Env(target)
	cmd, out, errs := r.fakeSSH(env, "alice@127.0.0.1's password: ")
	q := r.waiting()
	if q.Kind != KindSecret || q.Target != target || !q.Remote {
		t.Fatalf("question %+v", q)
	}
	get := httptest.NewRecorder()
	r.http.ServeHTTP(get, httptest.NewRequest("GET", "/", nil))
	if code := r.post("/answer", q.ID, secret); code != http.StatusNoContent {
		t.Fatalf("answer: %d", code)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err, errs)
	}
	if out.String() != secret+"\n" {
		t.Fatalf("ssh read %q", out)
	}
	done(true)

	// The same environment again: the token is used up.
	again, out2, _ := r.fakeSSH(env, "password: ")
	if again.Wait() == nil || out2.Len() > 0 || len(r.Pending()) > 0 {
		t.Fatal("a used token was let in")
	}
	r.noLeak(secret, map[string]string{"ssh's stderr": errs.String(), "the list": get.Body.String(),
		"ssh's environment": strings.Join(env, "\n"), "the command line": strings.Join(cmd.Args, " ")})
}

func TestTokens(t *testing.T) {
	r := newRig(t)
	env, done := r.Env(Target{User: "bob", Host: "127.0.0.1"})
	defer done(false)

	// A wrong token, and none at all.
	for _, bad := range []string{tokenEnv + "=" + strings.Repeat("0", 64), tokenEnv + "="} {
		cmd, out, _ := r.fakeChain(append(append([]string{}, env...), bad), 1, false, "password: ")
		if cmd.Wait() == nil || out.Len() > 0 || len(r.Pending()) > 0 {
			t.Fatalf("%s was let in", bad)
		}
	}
	// A process that ssh did not start: here, the test itself.
	if askpass(r.path, envValue(env, tokenEnv), "password: ", &bytes.Buffer{}, nil) || len(r.Pending()) > 0 {
		t.Fatal("a process this one did not start was let in")
	}
	if !strings.Contains(r.logText(), "was not started by this process") {
		t.Fatalf("logs: %s", r.logText())
	}
	if bindNeeded { // a token no Bind tied to its ssh
		cmd, out, _ := r.fakeChain(env, 1, false, "password: ")
		if cmd.Wait() == nil || out.Len() > 0 || !strings.Contains(r.logText(), "not bound") {
			t.Fatalf("an unbound token was let in: %s", r.logText())
		}
	}

	// One host-key question, then one secret; nothing more. A second
	// host-key question voids the token.
	cmd, out, _ := r.fakeSSH(env, unknownKey, unknownKey, "Password: ")
	q := r.waiting()
	if q.Kind != KindHostKey || q.Fingerprint != "SHA256:abc+/=" {
		t.Fatalf("question %+v", q)
	}
	r.post("/accept", q.ID, "")
	if cmd.Wait() == nil || out.String() != "yes\n" || len(r.Pending()) > 0 {
		t.Fatalf("host key: %q", out)
	}
	if _, err := r.Bind(env, os.Getpid()); err == nil {
		t.Fatal("a used token was bound again")
	}
	// A cancel voids it too.
	env, done2 := r.Env(Target{User: "bob", Host: "127.0.0.1"})
	defer done2(false)
	cmd, out, _ = r.fakeSSH(env, "Password: ", "Password: ")
	r.post("/cancel", r.waiting().ID, "")
	if cmd.Wait() == nil || out.Len() > 0 {
		t.Fatal("a cancel gave an answer, or the token served again")
	}
}

const unknownKey = "The authenticity of host '[127.0.0.1]:2222 ([127.0.0.1]:2222)' can't be established.\n" +
	"ED25519 key fingerprint is SHA256:abc+/=.\nThis key is not known by any other names.\n" +
	"Are you sure you want to continue connecting (yes/no/[fingerprint])? "

func envValue(env []string, name string) string {
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, name+"="); ok {
			return v
		}
	}
	return ""
}

func TestClassify(t *testing.T) {
	other := strings.Replace(unknownKey, "established.", "established\nbut keys of different type are already known for this host.", 1)
	for _, c := range []struct {
		prompt   string
		first    bool
		kind, fp string
	}{
		{unknownKey, true, KindHostKey, "SHA256:abc+/="},
		{strings.Replace(unknownKey, "This key is not known by any other names.\n", "", 1), true, KindHostKey, "SHA256:abc+/="},
		{other, true, KindNewKeyType, "SHA256:abc+/="},
		{unknownKey, false, "", ""},                  // only as the first question
		{"(alice@host) " + unknownKey, true, "", ""}, // a server's prompt
		{strings.TrimSuffix(unknownKey, " "), true, "", ""},
		{unknownKey + "x", true, "", ""},
		{"Are you sure (yes/no)? SHA256:abc", true, "", ""},
		{"Are you sure (YES/NO)? ", true, "", ""}, // in any case
		{strings.ToUpper(unknownKey), true, "", ""},
		{"(alice@host) Verification code: ", true, KindSecret, ""},
		{"alice@127.0.0.1's password: ", true, KindSecret, ""},
	} {
		if kind, fp := classify(c.prompt, c.first); kind != c.kind || fp != c.fp {
			t.Errorf("%q, first %v: %q %q", c.prompt, c.first, kind, fp)
		}
	}
}

func TestTokenLife(t *testing.T) {
	r := newRig(t, func(o *Options) { o.TokenLife = 2 * time.Second }) // the askpass may take a second to start on a busy machine
	env, done := r.Env(Target{User: "dave", Host: "127.0.0.1"})
	defer done(false)
	time.Sleep(2200 * time.Millisecond)
	if cmd, _, _ := r.fakeSSH(env, "Password: "); cmd.Wait() == nil || len(r.Pending()) > 0 {
		t.Fatal("a token was let in long after Env, with no Bind")
	}
	// The life starts again at Bind, and when a question ends: this one
	// asks after Env's life, within Bind's.
	env, done = r.Env(Target{User: "dave", Host: "127.0.0.1"})
	defer done(false)
	time.Sleep(1400 * time.Millisecond)
	cmd, out, _ := r.fakeSSH(env, "@sleep 1", unknownKey, "@sleep 3", "Password: ")
	q := r.waiting()
	time.Sleep(2400 * time.Millisecond) // the person takes their time
	r.post("/accept", q.ID, "")
	if cmd.Wait() == nil || out.String() != "yes\n" || len(r.Pending()) > 0 {
		t.Fatalf("ssh read %q: a token was let in long after its host-key question, or a slow answer refused", out)
	}
	// Tokens bound together live while one of them asks: hop 2 asks
	// only once hop 1 has logged in.
	two := func(n int) Target { return Target{User: "dave", Host: "127.0.0.1", Port: 2200 + n, Hop: n, Hops: 2} }
	env1, _ := r.Env(two(1))
	env2, _ := r.Env(two(2))
	both := append(append([]string{}, env1...), env2...)
	cmd, out, _ = r.start(both, true, "/bin/sh", "-c",
		`BITTLE_SSH_HOP=1 /bin/sh "$0" "$1"; BITTLE_SSH_HOP=2 "$SSH_ASKPASS" "$1"; exit $?`, r.script(), "Password: ")
	for _, want := range []Target{two(1), two(2)} {
		q = r.waiting()
		if q.Target != want {
			t.Fatalf("asked for %+v", q.Target)
		}
		time.Sleep(2400 * time.Millisecond)
		r.post("/answer", q.ID, fmt.Sprint("pw", want.Hop))
		for i := 0; i < 100 && len(r.Pending()) > 0 && r.Pending()[0].ID == q.ID; i++ {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if cmd.Wait() != nil || out.String() != "pw1\npw2\n" {
		t.Fatalf("the chain read %q; logs: %s", out, r.logText())
	}
}

// Each kind of question takes only its own answer.
func TestReplyKinds(t *testing.T) {
	r := newRig(t)
	env, done := r.Env(Target{User: "erin", Host: "127.0.0.1"})
	defer done(false)
	cmd, out, _ := r.fakeSSH(env, unknownKey, "Password: ")
	q := r.waiting()
	if r.post("/answer", q.ID, "yes") != http.StatusNotFound {
		t.Fatal("a host-key question took an answer")
	}
	r.post("/accept", q.ID, "")
	for i := 0; i < 500 && (len(r.Pending()) == 0 || r.Pending()[0].ID == q.ID); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	q = r.waiting()
	if q.Kind != KindSecret || r.post("/accept", q.ID, "") != http.StatusNotFound {
		t.Fatal("a secret question took an accept")
	}
	r.post("/answer", q.ID, "pw")
	if cmd.Wait() != nil || out.String() != "yes\npw\n" {
		t.Fatalf("ssh read %q", out)
	}
}

// The newline after askpass's call can arrive after the call was read; it
// must not cancel the question. The lengths are where the decoder's buffer
// ends just before it.
func TestPromptLengths(t *testing.T) {
	r := newRig(t)
	for _, base := range []int{424, 1448, 3496, 7592, 15784} {
		for n := base - 1; n <= base+1; n++ {
			env, done := r.Env(Target{User: "fay", Host: "127.0.0.1"})
			cmd, out, _ := r.fakeSSH(env, strings.Repeat("a", n))
			q := r.waiting()
			time.Sleep(20 * time.Millisecond)
			if code := r.post("/answer", q.ID, "pw"); code != http.StatusNoContent {
				t.Errorf("prompt of %d: answer %d", n, code)
			}
			if cmd.Wait() != nil || out.String() != "pw\n" {
				t.Errorf("prompt of %d: ssh read %q", n, out)
			}
			done(true)
		}
	}
}

// ssh gives a ProxyJump hop its own environment, token and all; it sits one
// deeper than the hop the token is for, and is refused.
func TestInnerHop(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the peer check is Linux's")
	}
	r := newRig(t)
	env, done := r.Env(Target{User: "gus", Host: "127.0.0.1", Hop: 1})
	defer done(false)
	cmd, out, _ := r.fakeChain(env, 2, true, "Password: ", "Password: ")
	if cmd.Wait() == nil || out.Len() > 0 || len(r.Pending()) > 0 {
		t.Fatal("an inner hop was let in")
	}
	if !strings.Contains(r.logText(), "2 deep, with the token of the one 1 deep") {
		t.Fatalf("logs: %s", r.logText())
	}
	env, done = r.Env(Target{User: "gus", Host: "127.0.0.1", Hop: 1})
	defer done(false)
	cmd, out, _ = r.fakeSSH(env, "Password: ")
	r.post("/answer", r.waiting().ID, "pw")
	if cmd.Wait() != nil || out.String() != "pw\n" {
		t.Fatal("the first hop was refused")
	}
}

// A chain of two ssh hops, the first under the second as its ProxyCommand:
// each askpass picks its hop's token by HopEnv, and a token answers only at
// its hop's depth.
func TestHopTokens(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the peer check is Linux's")
	}
	r := newRig(t)
	one := Target{User: "hal", Host: "127.0.0.1", Port: 2201, Hop: 1, Hops: 2}
	two := Target{User: "hal", Host: "127.0.0.1", Port: 2202, Hop: 2, Hops: 2}
	try := func(hop string, depth int, want *Target) {
		t.Helper()
		env1, done1 := r.Env(one)
		defer done1(false)
		env2, done2 := r.Env(two)
		defer done2(false)
		if envValue(env2, tokenEnv+"_2") == "" || envValue(env2, tokenEnv) != "" {
			t.Fatalf("hop 2's variables: %q", env2)
		}
		both := append(append([]string{}, env1...), env2...)
		cmd, out, _ := r.fakeChain(append(both, HopEnv+"="+hop), depth, true, "Password: ")
		if want == nil {
			if cmd.Wait() == nil || out.Len() > 0 || len(r.Pending()) > 0 {
				t.Fatalf("hop %s at depth %d was let in", hop, depth)
			}
			return
		}
		q := r.waiting()
		if q.Target != *want {
			t.Fatalf("hop %s at depth %d asked for %+v", hop, depth, q.Target)
		}
		r.post("/cancel", q.ID, "")
		cmd.Wait()
	}
	// The outermost ssh is hop 2; hop 1 is one deeper, under it.
	try("1", 1, nil) // hop 1's token in hop 2's place
	try("2", 2, nil) // hop 2's token in hop 1's place
	try("3", 1, nil) // no such hop
	try("2", 1, &two)
	try("1", 2, &one)
}

// A token bound to one ssh answers no other process: not another child of
// this one that runs the same program, not one that runs another copy of
// the askpass, and Bind takes only a child of this process.
func TestBind(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the peer check is Linux's")
	}
	r := newRig(t)
	env, done := r.Env(Target{User: "ida", Host: "127.0.0.1"})
	defer done(false)
	if _, err := r.Bind(env, os.Getpid()); err == nil || !strings.Contains(err.Error(), "not a child") {
		t.Fatalf("bound to this process itself: %v", err)
	}
	env, done = r.Env(Target{User: "ida", Host: "127.0.0.1"})
	defer done(false)
	owner, ownOut, _ := r.fakeSSH(env, "@sleep 1", "Password: ")
	other, out, _ := r.fakeChain(env, 1, false, "Password: ")
	if other.Wait() == nil || out.Len() > 0 || !strings.Contains(r.logText(), "is not the program of the ssh its token is bound to") {
		t.Fatalf("another process was let in: %s", r.logText())
	}
	r.post("/answer", r.waiting().ID, "pw")
	if owner.Wait() != nil || ownOut.String() != "pw\n" {
		t.Fatalf("the bound ssh was refused: %q", ownOut)
	}

	// A copy of this program, as if the file had been replaced: SSH_ASKPASS
	// is /proc/PID/exe, so only a changed environment could run it.
	self, _ := os.Executable()
	copied := filepath.Join(r.dir, "copy")
	if b, err := exec.Command("cp", self, copied).CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	env, done = r.Env(Target{User: "ida", Host: "127.0.0.1"})
	defer done(false)
	if envValue(env, "SSH_ASKPASS") != fmt.Sprintf("/proc/%d/exe", os.Getpid()) {
		t.Fatalf("SSH_ASKPASS: %q", env)
	}
	cmd, out, _ := r.fakeSSH(append(env, "SSH_ASKPASS="+copied), "Password: ")
	if cmd.Wait() == nil || out.Len() > 0 || !strings.Contains(r.logText(), "does not run this program") {
		t.Fatalf("another askpass program was let in: %s", r.logText())
	}
}

// With an OpenSSH before 8.4 a host-key question must agree with the
// known-hosts file, since a server's prompt could have its text.
func TestOldSSH(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	for v, want := range map[string]bool{"OpenSSH_9.6p1 Ubuntu-3ubuntu13.20, OpenSSL 3.0.13": true, "OpenSSH_8.4p1": true,
		"OpenSSH_8.3p1": false, "OpenSSH_7.4p1, OpenSSL": false, "OpenSSH_for_Windows_9.5p1": true, "": false, "Sun_SSH_1.1": false} {
		if newSSH(v) != want {
			t.Errorf("%q: %v", v, !want)
		}
	}
	dir := t.TempDir()
	old := filepath.Join(dir, "ssh")
	os.WriteFile(old, []byte("#!/bin/sh\necho 'OpenSSH_8.2p1 Ubuntu-4ubuntu0.5, OpenSSL 1.1.1f' >&2\n"), 0o700)
	r := newRig(t, func(o *Options) { o.SSH = old })
	if !r.oldSSH() {
		t.Fatal("8.2 is old")
	}
	known := filepath.Join(dir, "known_hosts")
	target := Target{User: "jo", Host: "127.0.0.1", Port: 2222, KnownHosts: known}
	newType := strings.Replace(unknownKey, "established.", "established\nbut keys of different type are already known for this host.", 1)
	check := func(kind, prompt string, t2 Target, ok bool) {
		t.Helper()
		if why := r.confirmHostKey(kind, prompt, t2); (why == "") != ok {
			t.Errorf("%s with %q: %q", kind, t2.KnownHosts, why)
		}
	}
	check(KindHostKey, unknownKey, target, true) // no file yet
	check(KindHostKey, unknownKey, Target{User: "jo", Host: "127.0.0.1", Port: 2222}, false)
	if b, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, "host")).CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	pub, _ := os.ReadFile(filepath.Join(dir, "host.pub"))
	os.WriteFile(known, append([]byte("[127.0.0.1]:2222 "), pub...), 0o600)
	check(KindHostKey, unknownKey, target, false)                                                // the host's key is known: a server's prompt
	check(KindNewKeyType, newType, target, false)                                                // ED25519 is known
	check(KindNewKeyType, strings.Replace(newType, "ED25519 key", "ECDSA key", 1), target, true) // a new type indeed
	check(KindNewKeyType, newType, Target{User: "jo", Host: "127.0.0.1", Port: 2223, KnownHosts: known}, false)
	check(KindHostKey, unknownKey, Target{User: "jo", Host: "127.0.0.1", Port: 2223, KnownHosts: known}, true)
}

// A changed key of a hop past the first is not fetched from here: the
// person is told, and can only dismiss it.
func TestReplaceInnerHop(t *testing.T) {
	r := newRig(t)
	target := Target{User: "kim", Host: "10.0.0.2", Hop: 2, Hops: 2}
	if ok, err := r.AskReplaceKey(context.Background(), target, filepath.Join(r.dir, "known_hosts")); ok || err == nil {
		t.Fatal("an inner hop's key was replaced")
	}
	q := r.waiting()
	if q.Kind != KindNotice || q.Target != target || q.Remote {
		t.Fatalf("question %+v", q)
	}
	if r.post("/accept", q.ID, "") != http.StatusNotFound || r.post("/cancel", q.ID, "") != http.StatusNoContent {
		t.Fatal("a notice takes only a dismissal")
	}
}

// A question for a target that was asked about before says how often.
func TestAgain(t *testing.T) {
	r := newRig(t)
	target := Target{User: "lee", Host: "127.0.0.1"}
	for i := 0; i < 3; i++ {
		env, done := r.Env(target)
		cmd, _, _ := r.fakeSSH(env, "Password: ")
		q := r.waiting()
		if q.Again != i {
			t.Fatalf("question %d says again %d", i, q.Again)
		}
		r.post("/cancel", q.ID, "")
		cmd.Wait()
		done(false)
	}
}

func TestDoneEndsQuestion(t *testing.T) {
	r := newRig(t)
	env, done := r.Env(Target{User: "carol", Host: "127.0.0.1"})
	cmd, _, _ := r.fakeSSH(env, "Password: ")
	q := r.waiting()
	done(false)
	if cmd.Wait() == nil || len(r.Pending()) > 0 {
		t.Fatal("the question outlived its ssh")
	}
	if r.post("/answer", q.ID, "late") != http.StatusNotFound {
		t.Fatal("an ended question took an answer")
	}
	// The socket's folder is private, and goes with Close.
	if fi, err := os.Stat(r.Server.dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("folder: %v %v", fi.Mode(), err)
	}
	r.Close()
	if _, err := net.Dial("unix", r.path); err == nil {
		t.Fatal("the socket lives on")
	}
	if _, err := os.Stat(r.Server.dir); err == nil {
		t.Fatal("the folder lives on")
	}
}

func TestChangedKey(t *testing.T) {
	stderr := "@@@\n@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @\n...\nHost key for [127.0.0.1]:2222 has changed and you have requested strict checking.\nHost key verification failed.\n"
	if h, ok := ChangedKey(stderr); !ok || h != "[127.0.0.1]:2222" {
		t.Fatal(h, ok)
	}
	if _, ok := ChangedKey("Permission denied (publickey)."); ok {
		t.Fatal("not a changed key")
	}
}
