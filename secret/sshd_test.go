package secret

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A real login: a user-level sshd on a loopback port, a key with a
// passphrase, an unknown host key and then a changed one. Skipped where no
// sshd can run without root.
func TestRealLogin(t *testing.T) {
	const sshd = "/usr/sbin/sshd"
	if _, err := os.Stat(sshd); err != nil {
		t.Skip("no sshd")
	}
	r := newRig(t)
	dir := r.dir
	secret := randomSecret()
	me, _ := user.Current()
	keyType := "ed25519"
	keygen := func(args ...string) {
		if out, err := exec.Command("ssh-keygen", append([]string{"-q", "-t", keyType}, args...)...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	// Only the test's setup puts the passphrase on a command line.
	keygen("-N", secret, "-f", filepath.Join(dir, "user"))
	pub, _ := os.ReadFile(filepath.Join(dir, "user.pub"))
	os.WriteFile(filepath.Join(dir, "authorized_keys"), pub, 0o600)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	conf := filepath.Join(dir, "sshd_config")
	os.WriteFile(conf, []byte(fmt.Sprintf("Port %d\nListenAddress 127.0.0.1\nHostKey %s/host\nAuthorizedKeysFile %s/authorized_keys\n"+
		"StrictModes no\nUsePAM no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPidFile none\nLogLevel VERBOSE\n", port, dir, dir)), 0o600)

	var server *exec.Cmd
	start := func() {
		os.Remove(filepath.Join(dir, "host"))
		os.Remove(filepath.Join(dir, "host.pub"))
		keygen("-N", "", "-f", filepath.Join(dir, "host"))
		server = exec.Command(sshd, "-D", "-f", conf, "-E", filepath.Join(dir, "sshd.log"))
		if err := server.Start(); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100; i++ {
			if c, err := net.Dial("tcp", fmt.Sprint("127.0.0.1:", port)); err == nil {
				c.Close()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		log, _ := os.ReadFile(filepath.Join(dir, "sshd.log"))
		server.Process.Kill()
		server.Wait()
		t.Skip("sshd did not start without root: ", string(log))
	}
	stop := func() { server.Process.Kill(); server.Wait() }
	start()
	defer func() { stop() }()

	known := filepath.Join(dir, "known_hosts")
	target := Target{User: me.Username, Host: "127.0.0.1", Port: port, Hop: 1, Purpose: "a test", KnownHosts: known}
	var stderrs []string
	login := func() bool {
		env, done := r.Env(target)
		args := append(SSHOptions(known, target), "-F", "/dev/null", "-i", filepath.Join(dir, "user"), "-o", "IdentitiesOnly=yes",
			"-o", "IdentityAgent=none", "-o", "PasswordAuthentication=no", "-o", "KbdInteractiveAuthentication=no",
			"-o", "ConnectTimeout=5", "-p", fmt.Sprint(port), me.Username+"@127.0.0.1", "true")
		cmd := exec.Command("ssh", args...)
		cmd.Env = append(os.Environ(), env...)
		var errs bytes.Buffer
		cmd.Stderr = &errs
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Bind(env, cmd.Process.Pid); err != nil {
			t.Fatal(err)
		}
		err := cmd.Wait()
		done(err == nil)
		stderrs = append(stderrs, errs.String())
		return err == nil
	}
	// The person: accepts any host key, types the passphrase.
	ctx, cancel := context.WithCancel(context.Background())
	var kinds []string // of the questions, in order
	seen := map[string]bool{}
	person := make(chan struct{})
	go func() {
		defer close(person)
		for ctx.Err() == nil {
			for _, q := range r.Pending() {
				if q.Target != target {
					t.Errorf("question for %+v", q.Target)
				}
				r.mu.Lock()
				if !seen[q.ID] {
					seen[q.ID], kinds = true, append(kinds, q.Kind)
				}
				r.mu.Unlock()
				if q.Kind == KindSecret {
					r.post("/answer", q.ID, secret)
				} else {
					r.post("/accept", q.ID, "")
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	defer func() { cancel(); <-person }()

	if !login() {
		t.Fatalf("first login failed: %s", stderrs)
	}
	stop()
	start() // with a new host key
	if login() {
		t.Fatal("a changed host key was let through")
	}
	if _, ok := ChangedKey(stderrs[1]); !ok {
		t.Fatalf("changed key not seen: %s", stderrs[1])
	}
	if ok, err := r.AskReplaceKey(ctx, target, known); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if !login() {
		t.Fatalf("login after replacing the key failed: %s", stderrs[2])
	}
	// A key of a type the file doesn't have is never a plain unknown key:
	// OpenSSH 9.6 fails as for a changed key; older ones ask, and that
	// question is a newkeytype one (TestClassify).
	stop()
	keyType = "ecdsa"
	start()
	if login() {
		t.Fatal("a key of a new type was let through")
	}
	if _, ok := ChangedKey(stderrs[3]); !ok && !strings.Contains(stderrs[3], "different type") {
		t.Fatalf("new key type not seen: %s", stderrs[3])
	}
	r.mu.Lock()
	got := strings.Join(kinds, " ")
	r.mu.Unlock()
	if want := "hostkey secret changedkey secret"; !strings.HasPrefix(got, want) {
		t.Errorf("questions %q, want %q", got, want)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "sshd.log"))
	r.noLeak(secret, map[string]string{"ssh's stderr": strings.Join(stderrs, "\n"), "sshd's log": string(log)})
	if !strings.Contains(r.logText(), "worked") {
		t.Fatalf("logs: %s", r.logText())
	}
}
