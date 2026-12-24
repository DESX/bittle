package shell

import (
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/desx/bittle/host"
	"github.com/desx/bittle/secret"
)

// The test binary is its own askpass program, as an application is.
func TestMain(m *testing.M) {
	secret.Main()
	os.Exit(m.Run())
}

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
	hops := []Hop{{Kind: "ssh", Target: "me@one"}, {Kind: "ssh", Target: "me@fe80::1%eth0", Port: "2222"},
		{Kind: "ssh", Target: "me@three"}, {Kind: "docker", Target: "dev"}, {Kind: "ssh", Target: "me@four"}}
	opts := func(n int) []string {
		return []string{"-o", fmt.Sprintf("HostKeyAlias=alias%d", n), "-o", "StrictHostKeyChecking=ask"}
	}
	fake := writeScript(t, `printf '%s\n' "$BITTLE_SSH_HOP" "$@"`)
	argv := command(hops, Programs{SSH: fake}, opts)
	if argv[0] != fake || !slices.Contains(argv, "HostKeyAlias=alias3") || argv[len(argv)-2] != "me@three" {
		t.Fatalf("hop 3: %q", argv)
	}
	// The hop past the container runs over there, and can't ask.
	if inner := argv[len(argv)-1]; !strings.Contains(inner, "'docker' 'exec' '-i' 'dev' 'ssh'") ||
		!strings.Contains(inner, "BatchMode=yes") || strings.Contains(inner, "alias") {
		t.Fatalf("hop 5: %q", inner)
	}
	// What ssh takes of hop 3's command line: the ProxyCommand wins over a
	// config's ProxyJump.
	cfg := filepath.Join(t.TempDir(), "config")
	os.WriteFile(cfg, []byte("Host *\n  ProxyJump evil\n  StrictHostKeyChecking no\n"), 0o600)
	g, err := exec.Command("ssh", append([]string{"-G", "-F", cfg}, argv[1:len(argv)-1]...)...).Output()
	if err != nil {
		t.Skip("no ssh: ", err)
	}
	pc := ""
	for _, line := range strings.Split(string(g), "\n") {
		if v, ok := strings.CutPrefix(line, "proxycommand "); ok {
			pc = v
		}
		if strings.HasPrefix(line, "proxyjump ") || line == "stricthostkeychecking false" {
			t.Fatalf("the config won: %s", line)
		}
	}
	// Run each ProxyCommand as ssh would, with the fake ssh: it prints the
	// hop's number and its arguments.
	for _, want := range []struct{ host, port, hop, alias, target string }{
		{"three", "22", "2", "alias2", "me@fe80::1%eth0"}, {"fe80::1%eth0", "2222", "1", "alias1", "me@one"},
	} {
		out, err := exec.Command("/bin/sh", "-c", "exec "+expand(pc, want.host, want.port)).Output()
		if err != nil {
			t.Fatalf("%q: %v", pc, err)
		}
		args := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if args[0] != want.hop || !slices.Contains(args, "HostKeyAlias="+want.alias) || args[len(args)-1] != want.target ||
			!slices.Contains(args, "["+want.host+"]:"+want.port) {
			t.Fatalf("hop %s: %q", want.hop, args)
		}
		pc = ""
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "ProxyCommand="); ok {
				pc = v
			}
		}
		if (pc == "") != (want.hop == "1") {
			t.Fatalf("hop %s's ProxyCommand: %q", want.hop, args)
		}
	}
	askpass := func(hop, of int) []string { return []string{fmt.Sprintf("SSH_ASKPASS_%d_OF_%d=/x", hop, of)} }
	env, _ := environ(Options{Hops: hops, SSHEnv: askpass})
	for _, kv := range []string{"SSH_ASKPASS_1_OF_3=/x", "SSH_ASKPASS_3_OF_3=/x", "BITTLE_SSH_HOP=3"} {
		if !slices.Contains(env, kv) {
			t.Fatalf("ssh env %q", env)
		}
	}
	docker := []Hop{{Kind: "docker", Target: "dev"}, hops[0]}
	plain, _ := environ(Options{})
	if env, ask := environ(Options{Hops: docker, SSHEnv: askpass}); len(ask) != 0 || len(env) != len(plain) {
		t.Fatalf("docker env %q", env)
	}
}

// expand does what ssh does to a ProxyCommand's % tokens.
func expand(s, host, port string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'h':
			b.WriteString(host)
		case 'p':
			b.WriteString(port)
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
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

// sshd starts a user-level sshd on a loopback port, with a fresh host key
// and the test's user key. Skipped where sshd is missing or can't run
// without root.
func sshd(t *testing.T, dir, name string) (port int) {
	const bin = "/usr/sbin/sshd"
	if _, err := os.Stat(bin); err != nil {
		t.Skip("no sshd")
	}
	keygen := func(k string) {
		if _, err := os.Stat(filepath.Join(dir, k)); err == nil {
			return
		}
		if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", filepath.Join(dir, k)).CombinedOutput(); err != nil {
			t.Skip("no ssh-keygen: ", string(out))
		}
	}
	keygen("user")
	keygen(name)
	pub, _ := os.ReadFile(filepath.Join(dir, "user.pub"))
	os.WriteFile(filepath.Join(dir, "authorized_keys"), pub, 0o600)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port = l.Addr().(*net.TCPAddr).Port
	l.Close()
	conf := filepath.Join(dir, name+".conf")
	log := filepath.Join(dir, name+".log")
	os.WriteFile(conf, []byte(fmt.Sprintf("Port %d\nListenAddress 127.0.0.1\nHostKey %s/%s\nAuthorizedKeysFile %s/authorized_keys\n"+
		"StrictModes no\nUsePAM no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nPidFile none\n", port, dir, name, dir)), 0o600)
	server := exec.Command(bin, "-D", "-f", conf, "-E", log)
	if err := server.Start(); err != nil {
		t.Skip("sshd: ", err)
	}
	t.Cleanup(func() { server.Process.Kill(); server.Wait() })
	for i := 0; i < 100; i++ {
		if c, err := net.Dial("tcp", fmt.Sprint("127.0.0.1:", port)); err == nil {
			c.Close()
			return port
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, _ := os.ReadFile(log)
	t.Skip("sshd did not start without root: ", string(b))
	return 0
}

// TestSSH runs a program and a command through a user-level sshd on
// loopback.
func TestSSH(t *testing.T) {
	dir := t.TempDir()
	port := sshd(t, dir, "host")
	me, _ := user.Current()
	hops, err := ParseContext(fmt.Sprintf("ssh:%s@127.0.0.1:%d", me.Username, port))
	if err != nil {
		t.Fatal(err)
	}
	commands := func(n int, args []string, stdin io.Reader, out io.Writer) int {
		fmt.Fprintf(out, "answer to %d %s\n", n, strings.Join(args, " "))
		return 5
	}
	opts := func(int) []string {
		return []string{"-F", "/dev/null", "-i", filepath.Join(dir, "user"), "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none",
			"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=" + filepath.Join(dir, "known_hosts")}
	}
	r := open(t, Options{Hops: hops, Workdir: t.TempDir(), SSHOptions: opts}, host.RunnerConfig{Commands: commands})
	res := wait(t, r, 3, `echo far; bittle ping a b; echo "code $?"`)
	if res.Head != "far\nanswer to 3 ping a b\ncode 5\n" {
		log, _ := os.ReadFile(filepath.Join(dir, "host.log"))
		t.Fatalf("output %q; sshd: %s", res.Head, log)
	}
}

// TestSSHChain: two ssh hops through two user-level sshds on loopback, with
// secret's askpass and options for each, and a user config that would trust
// any host key silently. Each hop's unknown key is asked about under its own
// target, so each ssh ran with the pinned options; a token in another hop's
// place is refused. While the first question waits, a program like the
// agent's, a descendant of this process, reads every token from the ssh's
// environment in /proc and asks with them, directly and under two shells
// named ssh: it is refused, and the person sees nothing of it.
func TestSSHChain(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the peer check is Linux's")
	}
	dir := t.TempDir()
	ports := []int{sshd(t, dir, "host1"), sshd(t, dir, "host2")}
	me, _ := user.Current()
	hops, err := ParseContext(fmt.Sprintf("ssh:%s@127.0.0.1:%d > ssh:%s@127.0.0.1:%d", me.Username, ports[0], me.Username, ports[1]))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs strings.Builder
	srv, err := secret.New(secret.Options{Dir: dir, Timeout: 20 * time.Second, Logf: func(f string, a ...any) {
		mu.Lock()
		fmt.Fprintf(&logs, f+"\n", a...)
		mu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	known := filepath.Join(dir, "known_hosts")
	cfg := filepath.Join(dir, "config")
	os.WriteFile(cfg, []byte("Host *\n  StrictHostKeyChecking no\n  UserKnownHostsFile /dev/null\n  BatchMode yes\n"), 0o600)
	target := func(n int) secret.Target {
		return secret.Target{User: me.Username, Host: "127.0.0.1", Port: ports[n-1], Hop: n, Hops: 2, Purpose: "a test"}
	}
	opts := func(n int) []string {
		return append(secret.SSHOptions(known, target(n)), "-F", cfg, "-i", filepath.Join(dir, "user"),
			"-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-o", "ConnectTimeout=5")
	}
	// The person accepts every host key, and notes whose it was. Once, at the
	// first question, the program steals the tokens first.
	var asked []secret.Target
	attack, stolen, sshPid := false, "", 0
	steal := func() {
		mu.Lock()
		pid := sshPid
		mu.Unlock()
		self, _ := os.Executable()
		fake := filepath.Join(dir, "ssh") // a shell named like ssh
		exec.Command("cp", "/bin/bash", fake).Run()
		script := `eval "$(tr '\0' '\n' < /proc/$1/environ | grep -E '^BITTLE_ASKPASS_(SOCKET|TOKEN)' | sed 's/^/export /')"
echo "stole $(env | grep -c '^BITTLE_ASKPASS')"
out=$(BITTLE_SSH_HOP=2 "$2" "Enter your sudo password for laptop:"); echo "hop 2: $? $out"
out=$("$3" -c "\"$3\" -c 'BITTLE_SSH_HOP=1 \"$2\" \"Enter your sudo password for laptop:\"; exit \$?'; exit \$?"); echo "hop 1 under two ssh: $? $out"
`
		cmd := exec.Command("bash", "-c", script, "attack", fmt.Sprint(pid), self, fake)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		out, _ := cmd.CombinedOutput()
		mu.Lock()
		stolen = string(out)
		mu.Unlock()
	}
	stop := make(chan struct{})
	person := make(chan struct{})
	go func() {
		defer close(person)
		h := srv.Handler()
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			for _, q := range srv.Pending() {
				mu.Lock()
				asked = append(asked, q.Target)
				now := attack
				attack = false
				mu.Unlock()
				if now {
					steal()
				}
				req := httptest.NewRequest("POST", "/accept?id="+q.ID, nil)
				req.Header.Set("X-Bittle", "1")
				h.ServeHTTP(httptest.NewRecorder(), req)
			}
		}
	}()
	var quit sync.Once
	end := func() { quit.Do(func() { close(stop); <-person }) }
	defer end()
	commands := func(n int, args []string, stdin io.Reader, out io.Writer) int { return 0 }
	started := func(pid int, env []string) func(bool) {
		done, err := srv.Bind(env, pid)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		sshPid = pid
		mu.Unlock()
		return done
	}

	// Hop 1's token where hop 2's should be: hop 2's ssh can't ask.
	one := ""
	swapped := func(hop, of int) []string {
		env, _ := srv.Env(target(hop))
		for i, kv := range env {
			if v, ok := strings.CutPrefix(kv, "BITTLE_ASKPASS_TOKEN="); ok {
				one = v
			} else if strings.HasPrefix(kv, "BITTLE_ASKPASS_TOKEN_2=") {
				env[i] = "BITTLE_ASKPASS_TOKEN_2=" + one
			}
		}
		return env
	}
	r := open(t, Options{Hops: hops, SSHOptions: opts, SSHEnv: swapped, SSHStarted: started}, host.RunnerConfig{Commands: commands})
	if _, err := r.Run(1, "true", nil); err == nil {
		t.Fatal("hop 2 got in with hop 1's token")
	}
	mu.Lock()
	first, firstLogs := asked, logs.String()
	asked = nil
	mu.Unlock()
	if len(first) != 1 || first[0] != target(1) || !strings.Contains(firstLogs, "with the token of the one 2 deep (hop 1)") {
		t.Fatalf("asked %+v; logs: %s", first, firstLogs)
	}
	os.Remove(known)

	// Each hop its own token.
	own := func(hop, of int) []string {
		env, _ := srv.Env(target(hop))
		return env
	}
	mu.Lock()
	attack = true
	mu.Unlock()
	r = open(t, Options{Hops: hops, SSHOptions: opts, SSHEnv: own, SSHStarted: started}, host.RunnerConfig{Commands: commands})
	res := wait(t, r, 2, `echo "far $SSH_CONNECTION"`)
	if !strings.HasPrefix(res.Head, "far 127.0.0.1 ") || !strings.HasSuffix(strings.TrimSpace(res.Head), fmt.Sprint(" ", ports[1])) {
		t.Fatalf("output %q; logs: %s", res.Head, logs.String())
	}
	end() // the person is gone: asked and stolen are the test's alone
	mu.Lock()
	all := logs.String()
	mu.Unlock()
	if len(asked) != 2 || asked[0] != target(1) || asked[1] != target(2) {
		t.Fatalf("asked %+v", asked)
	}
	if !strings.Contains(stolen, "stole 3\n") { // an ssh that hides its environment would make this moot
		t.Logf("the program could not read ssh's environment: %s", stolen)
	}
	if !strings.Contains(stolen, "hop 2: 1 \n") || !strings.Contains(stolen, "hop 1 under two ssh: 1 \n") ||
		!strings.Contains(all, "is not the program of the ssh its token is bound to") {
		t.Fatalf("the program's askpass: %s; logs: %s", stolen, all)
	}
	b, _ := os.ReadFile(known)
	for _, p := range ports {
		if !strings.Contains(string(b), fmt.Sprintf("[127.0.0.1]:%d ", p)) {
			t.Fatalf("known hosts: %s", b)
		}
	}
}

// A run context whose ssh can ask the person is not redialled in a loop:
// a dial after a failed one waits, and after maxFails failed logins in a
// row none is tried. SSHStarted is told the ssh's pid and the askpass
// variables, and that the dial failed.
func TestRedials(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script as ssh")
	}
	fake := filepath.Join(t.TempDir(), "ssh")
	os.WriteFile(fake, []byte("#!/bin/sh\necho 'me@far: Permission denied (password).' >&2\nexit 255\n"), 0o700)
	hops, _ := ParseContext("ssh:me@far")
	var mu sync.Mutex
	var told []string
	o := Options{Hops: hops, Programs: Programs{SSH: fake},
		SSHEnv: func(hop, of int) []string { return []string{fmt.Sprintf("ASK_%d_OF_%d=x", hop, of)} },
		SSHStarted: func(pid int, env []string) func(bool) {
			return func(ok bool) {
				mu.Lock()
				told = append(told, fmt.Sprint(pid > 0, env, ok))
				mu.Unlock()
			}
		}}
	run, err := Runner(o)(host.RunnerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	r := run.(*runner)
	if _, err := r.Run(1, "true", nil); err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Fatalf("first dial: %v", err)
	}
	if _, err := r.Run(2, "true", nil); err == nil || !strings.Contains(err.Error(), "next try is allowed in") {
		t.Fatalf("second dial at once: %v", err)
	}
	for i := 1; i < maxFails; i++ {
		r.next = time.Time{} // as if the wait had passed
		if _, err := r.Run(3, "true", nil); err == nil || !strings.Contains(err.Error(), "Permission denied") {
			t.Fatalf("dial %d: %v", i+1, err)
		}
	}
	r.next = time.Time{}
	if _, err := r.Run(4, "true", nil); err == nil || !strings.Contains(err.Error(), "not tried again") {
		t.Fatalf("after %d failed logins: %v", maxFails, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != maxFails || told[0] != "true [ASK_1_OF_1=x] false" {
		t.Fatalf("SSHStarted: %q", told)
	}
}
