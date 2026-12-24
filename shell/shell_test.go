package shell

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/desx/bittle/host"
)

// open makes a local runner in a fresh working directory.
func open(t *testing.T, o Options, cfg host.RunnerConfig) host.Runner {
	t.Helper()
	if o.Workdir == "" {
		o.Workdir = t.TempDir()
	}
	if o.Folder == "" {
		o.Folder = ".bittle/s1"
	}
	r, err := Runner(o)(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// wait runs a program and waits for its end.
func wait(t *testing.T, r host.Runner, n int, program string) host.Result {
	t.Helper()
	j, err := r.Run(n, program, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-j.Done():
	case <-time.After(10 * time.Second):
		b, _ := os.ReadFile(j.File())
		t.Logf("output so far: %q", b)
		l, _ := exec.Command("ls", "-la", filepath.Dir(filepath.Dir(j.File()))+"/ctl", filepath.Dir(filepath.Dir(j.File()))+"/bin").CombinedOutput()
		t.Logf("%s", l)
		t.Fatalf("program %d did not end", n)
	}
	return j.Result()
}

func TestRun(t *testing.T) {
	r := open(t, Options{}, host.RunnerConfig{Tail: 100})
	j, err := r.Run(1, "echo hello; seq 1 100000; exit 3", nil)
	if err != nil {
		t.Fatal(err)
	}
	<-j.Done()
	res := j.Result()
	if res.Code != 3 || res.Why != "" || !strings.HasPrefix(res.Head, "hello\n1\n2\n") || len(res.Head) != 2000 {
		t.Fatalf("result %d %q, head %q", res.Code, res.Why, res.Head)
	}
	if len(res.Tail) != 100 || !strings.HasSuffix(res.Tail, "99999\n100000\n") {
		t.Fatalf("tail %q", res.Tail)
	}
	data, err := os.ReadFile(j.File())
	if err != nil || int64(len(data)) != res.Size || res.Size != j.Size() {
		t.Fatalf("file %d bytes, size %d %d, %v", len(data), res.Size, j.Size(), err)
	}
	if res := wait(t, r, 2, "echo a; echo b >&2"); res.Code != 0 || res.Head != "a\nb\n" || res.Tail != "a\nb\n" {
		t.Fatalf("small output: %+v", res)
	}
}

// TestKill: a program that ignores TERM, and its children, end by force.
func TestKill(t *testing.T) {
	dir := t.TempDir()
	r := open(t, Options{Workdir: dir}, host.RunnerConfig{})
	j, err := r.Run(1, `trap "" TERM; echo started; sleep 30 & sleep 30`, nil)
	if err != nil {
		t.Fatal(err)
	}
	pg := group(t, dir, 1)
	start := time.Now()
	j.Kill()
	<-j.Done()
	if d := time.Since(start); d > 4500*time.Millisecond || j.Result().Code == 0 || j.Result().Why != "" {
		t.Fatalf("after %v: %+v", d, j.Result())
	}
	gone(t, pg, time.Second)
}

// TestCommands streams a large answer, reads stdin, and checks the words that
// do nothing and the clean environment.
func TestCommands(t *testing.T) {
	t.Setenv("FAKE_KEY", "secret")
	var mu sync.Mutex
	var calls []string
	commands := func(n int, args []string, stdin io.Reader, out io.Writer) int {
		mu.Lock()
		calls = append(calls, fmt.Sprint(n, args))
		mu.Unlock()
		switch args[0] {
		case "big":
			line := strings.Repeat("x", 99) + "\n"
			for i := 0; i < 50000; i++ { // 5 MB
				if _, err := io.WriteString(out, line); err != nil {
					return 1
				}
			}
			return 0
		case "cat":
			io.Copy(out, stdin)
			return 4
		}
		return 2
	}
	r := open(t, Options{Env: []string{"MINE=1"}}, host.RunnerConfig{Prefix: "bt", Words: []string{"start"}, Commands: commands})
	res := wait(t, r, 7, `bt big | wc -c; bt big | tail -c 3 | od -c | head -1
echo hi there | bt cat -; echo "code $?"
bt start 2 "hello"; echo "start $?"; command bt start 3; echo "stub $?"
echo "key ${FAKE_KEY-none} mine $MINE run ${BITTLE_RUN:+set}"`)
	want := "5000000\n0000000   x   x  \\n\nhi there\ncode 4\nstart 0\nstub 0\nkey none mine 1 run set\n"
	if strings.Join(strings.Fields(res.Head), " ") != strings.Join(strings.Fields(want), " ") {
		t.Fatalf("output %q, want %q", res.Head, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(calls, []string{"7 [big]", "7 [big]", "7 [cat hi there\n]"}) {
		t.Fatalf("calls %q", calls)
	}
}

func TestMaxOutput(t *testing.T) {
	r := open(t, Options{MaxOutput: 1e6}, host.RunnerConfig{})
	res := wait(t, r, 1, "head -c 2000000 /dev/zero; sleep 30")
	if res.Why != "killed: its output passed 1 MB" {
		t.Fatalf("%+v", res.Why)
	}
}

func TestLowDisk(t *testing.T) {
	r := open(t, Options{MinFree: 1e18}, host.RunnerConfig{})
	if res := wait(t, r, 1, "sleep 30"); res.Why != "killed: less than 1000000 TB free on the disk" {
		t.Fatalf("%+v", res.Why)
	}
}

// TestCrash: a new runner kills what a runner that died left running.
func TestCrash(t *testing.T) {
	dir := t.TempDir()
	r := open(t, Options{Workdir: dir}, host.RunnerConfig{})
	if _, err := r.Run(1, "sleep 300", nil); err != nil {
		t.Fatal(err)
	}
	pg := group(t, dir, 1)
	if !alive(pg) {
		t.Fatal("the program does not run")
	}
	exec.Command("kill", "-9", fmt.Sprint(r.(*runner).conn.cmd.Process.Pid)).Run()
	defer exec.Command("kill", "-9", "--", "-"+pg).Run()

	r2 := open(t, Options{Workdir: dir}, host.RunnerConfig{})
	wait(t, r2, 2, "true")
	gone(t, pg, 3*time.Second)
}

func TestCommand(t *testing.T) {
	hops := []Hop{{Kind: "ssh", Target: "me@one"}, {Kind: "ssh", Target: "me@two", Port: "2222"}}
	argv := command(hops, Programs{SSH: "myssh"}, []string{"-o", "StrictHostKeyChecking=ask"})
	if argv[0] != "myssh" || !slices.Contains(argv, "StrictHostKeyChecking=ask") || slices.Contains(argv, "BatchMode=yes") {
		t.Fatalf("first hop: %q", argv)
	}
	inner := argv[len(argv)-1]
	if strings.Contains(inner, "StrictHostKeyChecking") || !strings.Contains(inner, "BatchMode=yes") || !strings.Contains(inner, "'2222'") {
		t.Fatalf("second hop: %q", inner)
	}
	askpass := func() []string { return []string{"SSH_ASKPASS=/x"} }
	if env := environ(Options{Hops: hops, SSHEnv: askpass}); !slices.Contains(env, "SSH_ASKPASS=/x") {
		t.Fatalf("ssh env %q", env)
	}
	docker := []Hop{{Kind: "docker", Target: "dev"}, hops[0]}
	if env := environ(Options{Hops: docker, SSHEnv: askpass}); slices.Contains(env, "SSH_ASKPASS=/x") {
		t.Fatalf("docker env %q", env)
	}
}

// TestThroughput streams 20 MB through one answer.
func TestThroughput(t *testing.T) {
	block := []byte(strings.Repeat("y", 1<<20))
	commands := func(n int, args []string, stdin io.Reader, out io.Writer) int {
		for i := 0; i < 20; i++ {
			if _, err := out.Write(block); err != nil {
				return 1
			}
		}
		return 0
	}
	r := open(t, Options{}, host.RunnerConfig{Commands: commands})
	wait(t, r, 1, "true") // the dial is not part of it
	start := time.Now()
	res := wait(t, r, 2, "bittle big | wc -c")
	d := time.Since(start)
	if strings.TrimSpace(res.Head) != "20971520" {
		t.Fatalf("output %q", res.Head)
	}
	t.Logf("20 MB in %v: %.0f MB/s", d.Round(time.Millisecond), 20/d.Seconds())
	if d > 8*time.Second {
		t.Fatalf("20 MB took %v", d)
	}
}

// group reads a program's process group from its file at the far end.
func group(t *testing.T, dir string, n int) string {
	t.Helper()
	for i := 0; i < 50; i++ {
		b, _ := os.ReadFile(filepath.Join(dir, fmt.Sprintf(".bittle/s1/run/%d.pid", n)))
		if pg, _, _ := strings.Cut(string(b), " "); pg != "" {
			return pg
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("no pid file")
	return ""
}

func alive(pg string) bool { return exec.Command("kill", "-0", "--", "-"+pg).Run() == nil }

// gone waits until no process of a group is left.
func gone(t *testing.T, pg string, within time.Duration) {
	t.Helper()
	for end := time.Now().Add(within); alive(pg); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			exec.Command("kill", "-9", "--", "-"+pg).Run()
			t.Fatalf("group %s still runs after %v", pg, within)
		}
	}
}

// TestClose: Close returns at once, and every process of every program ends,
// those that ignore TERM too.
func TestClose(t *testing.T) {
	dir := t.TempDir()
	r := open(t, Options{Workdir: dir}, host.RunnerConfig{})
	for n := 1; n <= 2; n++ {
		if _, err := r.Run(n, `trap "" TERM; sleep 300 & sleep 300; wait`, nil); err != nil {
			t.Fatal(err)
		}
	}
	pgs := []string{group(t, dir, 1), group(t, dir, 2)}
	start := time.Now()
	r.Close()
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("Close took %v", d)
	}
	for _, pg := range pgs {
		gone(t, pg, 4*time.Second)
	}
	if _, err := r.Run(3, "true", nil); err == nil {
		t.Fatal("Run after Close")
	}
}

// TestCloseDial: Close ends a dial that waits, and Run gives up at once.
func TestCloseDial(t *testing.T) {
	r2 := open(t, Options{Programs: Programs{Bash: writeScript(t, "exec sleep 300")}}, host.RunnerConfig{})
	errc := make(chan error, 1)
	go func() { _, err := r2.Run(1, "true", nil); errc <- err }()
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	r2.Close()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("Run went on after Close")
		}
	case <-time.After(time.Second):
		t.Fatal("Run still dials after Close")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("Close took %v", d)
	}
}

func writeScript(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "fake-bash")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestBusyCommand: while a command hangs, Run, Kill and Close return at once,
// and the killed program is done within the bound.
func TestBusyCommand(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	commands := func(n int, args []string, stdin io.Reader, out io.Writer) int {
		<-release
		return 0
	}
	r := open(t, Options{}, host.RunnerConfig{Commands: commands})
	j, err := r.Run(1, "echo asking; bittle hang", nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50 && j.Size() == 0; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // the ask is out
	quick := func(what string, f func()) {
		start := time.Now()
		f()
		if d := time.Since(start); d > 50*time.Millisecond {
			t.Fatalf("%s took %v", what, d)
		}
	}
	var j2 host.Job
	quick("Run", func() { j2, err = r.Run(2, "sleep 300", nil) })
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	quick("Kill", j.Kill)
	<-j.Done()
	if d := time.Since(start); d > killWait+time.Second {
		t.Fatalf("done %v after Kill", d)
	}
	quick("Close", func() { r.Close() })
	select {
	case <-j2.Done():
	case <-time.After(killWait + time.Second):
		t.Fatal("program 2 is not done after Close")
	}
}

// TestSSH runs a program and a command through a user-level sshd on
// loopback. Skipped where sshd is missing or can't run without root.
func TestSSH(t *testing.T) {
	const sshd = "/usr/sbin/sshd"
	if _, err := os.Stat(sshd); err != nil {
		t.Skip("no sshd")
	}
	dir := t.TempDir()
	for _, k := range []string{"host", "user"} {
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, k)).CombinedOutput(); err != nil {
			t.Skip("no ssh-keygen: ", string(out))
		}
	}
	pub, _ := os.ReadFile(filepath.Join(dir, "user.pub"))
	os.WriteFile(filepath.Join(dir, "authorized_keys"), pub, 0o600)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	conf := filepath.Join(dir, "sshd_config")
	os.WriteFile(conf, []byte(fmt.Sprintf("Port %s\nListenAddress 127.0.0.1\nHostKey %s/host\nAuthorizedKeysFile %s/authorized_keys\n"+
		"StrictModes no\nUsePAM no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPidFile none\n", port, dir, dir)), 0o600)
	server := exec.Command(sshd, "-D", "-f", conf, "-E", filepath.Join(dir, "sshd.log"))
	if err := server.Start(); err != nil {
		t.Skip("sshd: ", err)
	}
	defer func() { server.Process.Kill(); server.Wait() }()
	up := false
	for i := 0; i < 100 && !up; i++ {
		if c, err := net.Dial("tcp", "127.0.0.1:"+port); err == nil {
			c.Close()
			up = true
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !up {
		log, _ := os.ReadFile(filepath.Join(dir, "sshd.log"))
		t.Skip("sshd did not start without root: ", string(log))
	}
	me, _ := user.Current()
	hops, err := ParseContext("ssh:" + me.Username + "@127.0.0.1:" + port)
	if err != nil {
		t.Fatal(err)
	}
	commands := func(n int, args []string, stdin io.Reader, out io.Writer) int {
		fmt.Fprintf(out, "answer to %d %s\n", n, strings.Join(args, " "))
		return 5
	}
	r := open(t, Options{Hops: hops, Workdir: t.TempDir(), SSHOptions: []string{"-F", "/dev/null", "-i", filepath.Join(dir, "user"),
		"-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=" + filepath.Join(dir, "known_hosts")}}, host.RunnerConfig{Commands: commands})
	res := wait(t, r, 3, `echo far; bittle ping a b; echo "code $?"`)
	if res.Head != "far\nanswer to 3 ping a b\ncode 5\n" {
		log, _ := os.ReadFile(filepath.Join(dir, "sshd.log"))
		t.Fatalf("output %q; sshd: %s", res.Head, log)
	}
}
