package shell

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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

func TestKill(t *testing.T) {
	r := open(t, Options{}, host.RunnerConfig{})
	j, err := r.Run(1, `trap "" TERM; echo started; sleep 30`, nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	j.Kill()
	<-j.Done()
	if d := time.Since(start); d > 4500*time.Millisecond || j.Result().Code == 0 || j.Result().Why != "" {
		t.Fatalf("after %v: %+v", d, j.Result())
	}
}

// TestCommands streams a large answer, reads stdin, and checks the words that
// do nothing and the clean environment.
func TestCommands(t *testing.T) {
	t.Setenv("FAKE_KEY", "secret")
	var calls []string
	commands := func(n int, args []string, stdin io.Reader, out io.Writer) int {
		calls = append(calls, fmt.Sprint(n, args))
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
	pidFile := filepath.Join(dir, ".bittle/s1/run/1.pid")
	var pg string
	for i := 0; i < 50 && pg == ""; i++ {
		time.Sleep(100 * time.Millisecond)
		b, _ := os.ReadFile(pidFile)
		pg, _, _ = strings.Cut(string(b), " ")
	}
	if pg == "" {
		t.Fatal("no pid file")
	}
	alive := func() bool { return exec.Command("kill", "-0", "--", "-"+pg).Run() == nil }
	if !alive() {
		t.Fatal("the program does not run")
	}
	exec.Command("kill", "-9", fmt.Sprint(r.(*runner).conn.cmd.Process.Pid)).Run()
	defer exec.Command("kill", "-9", "--", "-"+pg).Run()

	r2 := open(t, Options{Workdir: dir}, host.RunnerConfig{})
	wait(t, r2, 2, "true")
	for i := 0; i < 30 && alive(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if alive() {
		t.Fatal("the old program still runs")
	}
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
