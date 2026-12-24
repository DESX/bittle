package secret

import (
	"bytes"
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
func newRig(t *testing.T) *rig {
	r := &rig{t: t, dir: t.TempDir()}
	r.tmp = t.TempDir()
	t.Setenv("TMPDIR", r.tmp)
	s, err := New(Options{Timeout: 5 * time.Second,
		Logf: func(f string, a ...any) {
			r.mu.Lock()
			fmt.Fprintf(&r.logs, f+"\n", a...)
			r.mu.Unlock()
		},
		Events: func(e Event) {
			r.mu.Lock()
			r.events = append(r.events, e)
			r.mu.Unlock()
		}})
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
	r.t.Fatal("no question came")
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

// fakeSSH runs a shell script that calls askpass as ssh would, with the
// prompt as its argument. It returns what ssh would read, and its stderr.
func fakeSSH(t *testing.T, env []string, prompt string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
	script := filepath.Join(t.TempDir(), "ssh")
	os.WriteFile(script, []byte("#!/bin/sh\n\"$SSH_ASKPASS\" \"$1\"\ncode=$?\necho \"askpass ended: $code\" >&2\nexit $code\n"), 0o700)
	cmd := exec.Command("/bin/sh", script, prompt)
	cmd.Env = append(os.Environ(), env...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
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
	cmd, out, errs := fakeSSH(t, env, "alice@127.0.0.1's password: ")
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
	again, out2, _ := fakeSSH(t, env, "password: ")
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
		cmd, out, _ := fakeSSH(t, append(append([]string{}, env...), bad), "password: ")
		if cmd.Wait() == nil || out.Len() > 0 || len(r.Pending()) > 0 {
			t.Fatalf("%s was let in", bad)
		}
	}
	// A process that ssh did not start: here, the test itself.
	if askpass(r.path, strings.TrimPrefix(env[3], tokenEnv+"="), "password: ", &bytes.Buffer{}) || len(r.Pending()) > 0 {
		t.Fatal("a process this one did not start was let in")
	}
	if !strings.Contains(r.logText(), "was not started by this process") {
		t.Fatalf("logs: %s", r.logText())
	}

	// One host-key question, then one secret; nothing more.
	cmd, out, _ := fakeSSH(t, env, "ED25519 key fingerprint is SHA256:abc+/=.\nAre you sure you want to continue connecting (yes/no/[fingerprint])? ")
	q := r.waiting()
	if q.Kind != KindHostKey || q.Fingerprint != "SHA256:abc+/=" {
		t.Fatalf("question %+v", q)
	}
	r.post("/accept", q.ID, "")
	if cmd.Wait() != nil || out.String() != "yes\n" {
		t.Fatalf("host key: %q", out)
	}
	cmd, _, _ = fakeSSH(t, env, "Are you sure (yes/no)? ")
	if cmd.Wait() == nil {
		t.Fatal("a second host-key question was let in")
	}
	cmd, _, _ = fakeSSH(t, env, "Password: ")
	r.post("/cancel", r.waiting().ID, "")
	if cmd.Wait() == nil {
		t.Fatal("a cancel gave an answer")
	}
	cmd, _, _ = fakeSSH(t, env, "Password: ")
	if cmd.Wait() == nil {
		t.Fatal("a token was let in after its secret question")
	}
}

func TestDoneEndsQuestion(t *testing.T) {
	r := newRig(t)
	env, done := r.Env(Target{User: "carol", Host: "127.0.0.1"})
	cmd, _, _ := fakeSSH(t, env, "Password: ")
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
