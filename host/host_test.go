//go:build unix

package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// The test binary is also the command programs call: as "bittle" it sends its
// arguments over a socket and prints the answer.
func TestMain(m *testing.M) {
	if sock := os.Getenv("HOST_TEST_SOCKET"); sock != "" && filepath.Base(os.Args[0]) == "bittle" {
		c, err := net.Dial("unix", sock)
		if err != nil {
			os.Exit(9)
		}
		json.NewEncoder(c).Encode(append([]string{os.Getenv("HOST_TEST_PROGRAM")}, os.Args[1:]...))
		var code int
		r := bufio.NewReader(c)
		fmt.Fscanln(r, &code)
		io.Copy(os.Stdout, r)
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// localRunner runs programs with bash in a folder, each in its own group.
type localRunner struct {
	dir  string
	env  []string
	tail int // the bytes of the output's end that Result keeps, as RunnerConfig says
}

type localJob struct {
	file string
	cmd  *exec.Cmd
	done chan struct{}
	res  Result
	mu   sync.Mutex
	fns  []func([]byte)
}

// Write hands live output to Output's callbacks.
func (j *localJob) Write(b []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, fn := range j.fns {
		fn(append([]byte(nil), b...))
	}
	return len(b), nil
}

func newRunner(t *testing.T, dir string) func(RunnerConfig) (Runner, error) {
	return func(c RunnerConfig) (Runner, error) {
		bin := filepath.Join(dir, "bin")
		os.MkdirAll(bin, 0o700)
		self, _ := os.Executable()
		os.Remove(filepath.Join(bin, "bittle"))
		if err := os.Symlink(self, filepath.Join(bin, "bittle")); err != nil {
			return nil, err
		}
		sock := filepath.Join(dir, fmt.Sprintf("s%d.sock", c.Session))
		os.Remove(sock)
		l, err := net.Listen("unix", sock)
		if err != nil {
			return nil, err
		}
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					var args []string
					if json.NewDecoder(conn).Decode(&args) != nil || len(args) == 0 {
						return // a command killed before it asked
					}
					var n int
					fmt.Sscan(args[0], &n)
					var out strings.Builder
					code := c.Commands(n, args[1:], strings.NewReader(""), &out)
					fmt.Fprintf(conn, "%d\n%s", code, out.String())
				}()
			}
		}()
		t.Cleanup(func() { l.Close() })
		return &localRunner{dir: dir, env: []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOST_TEST_SOCKET=" + sock}, tail: c.Tail}, nil
	}
}

func (r *localRunner) Run(n int, program string, env []string) (Job, error) {
	j := &localJob{file: filepath.Join(r.dir, fmt.Sprintf("%d.out", n)), done: make(chan struct{})}
	out, err := os.Create(j.file)
	if err != nil {
		return nil, err
	}
	j.cmd = exec.Command("bash", "-c", program)
	j.cmd.Dir = r.dir
	j.cmd.Env = append(append(append([]string{}, r.env...), env...), fmt.Sprintf("HOST_TEST_PROGRAM=%d", n))
	w := io.MultiWriter(out, j)
	j.cmd.Stdout, j.cmd.Stderr = w, w
	j.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := j.cmd.Start(); err != nil {
		out.Close()
		return nil, err
	}
	go func() {
		j.cmd.Wait()
		out.Close()
		b, _ := os.ReadFile(j.file)
		size := int64(len(b))
		if r.tail > 0 && len(b) > r.tail {
			b = b[len(b)-r.tail:]
		}
		j.res = Result{Code: j.cmd.ProcessState.ExitCode(), Tail: string(b), Size: size}
		close(j.done)
	}()
	return j, nil
}

func (r *localRunner) Close() error        { return nil }
func (j *localJob) File() string           { return j.file }
func (j *localJob) Output(fn func([]byte)) { j.mu.Lock(); j.fns = append(j.fns, fn); j.mu.Unlock() }
func (j *localJob) Size() int64            { info, _ := os.Stat(j.file); return info.Size() }
func (j *localJob) Done() <-chan struct{}  { return j.done }
func (j *localJob) Result() Result         { return j.res }
func (j *localJob) Kill()                  { syscall.Kill(-j.cmd.Process.Pid, syscall.SIGKILL) }

// script is a model that replies from a list, and records what it was asked.
type script struct {
	mu      sync.Mutex
	replies []string
	asked   []Request
}

func (m *script) Chat(ctx context.Context, r Request, part func(string)) (Reply, error) {
	m.mu.Lock()
	m.asked = append(m.asked, r)
	var text string
	if len(m.replies) > 0 {
		text, m.replies = m.replies[0], m.replies[1:]
	}
	m.mu.Unlock()
	if text == "" {
		<-ctx.Done() // no more replies: wait to be stopped
		return Reply{}, ctx.Err()
	}
	if text == "FAIL" {
		return Reply{}, fmt.Errorf("told to fail")
	}
	part(text)
	return Reply{Text: text, Tokens: 100}, nil
}

func (m *script) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.asked)
}

func (m *script) last() Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.asked[len(m.asked)-1]
}

type rig struct {
	t     *testing.T
	dir   string
	model *script
	chat  Model                        // instead of model, if set
	spec  func(*Session) (Spec, error) // instead of the rig's, if set
	h     *Host
	mods  []Module
	gate  Gate
	lim   Limits
}

func newRig(t *testing.T, replies ...string) *rig {
	r := &rig{t: t, dir: t.TempDir(), model: &script{replies: replies}}
	r.lim = Limits{Watchdog: 3 * time.Second, WatchdogMin: 100 * time.Millisecond, Program: 2 * time.Second, Grace: 200 * time.Millisecond, Retry: 50 * time.Millisecond}
	return r
}

func (r *rig) open() *Host {
	spec := r.spec
	if spec == nil {
		spec = func(*Session) (Spec, error) {
			var m Model = r.model
			if r.chat != nil {
				m = r.chat
			}
			return Spec{Model: m, Runner: newRunner(r.t, r.dir), Limits: r.lim}, nil
		}
	}
	h, err := Open(Options{File: filepath.Join(r.dir, "record.trak"), Modules: r.mods, Gate: r.gate, Spec: spec})
	if err != nil {
		r.t.Fatal(err)
	}
	r.h = h
	return h
}

// until waits for a session's state, or fails.
func (r *rig) until(s *Session, state string) {
	r.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if s.State() == state {
			return
		}
	}
	r.t.Fatalf("session %d is %s, not %s", s.n, s.State(), state)
}

func TestLoop(t *testing.T) {
	r := newRig(t, "echo hello; bittle done")
	h := r.open()
	defer h.Close()
	s, err := h.Start("one")
	if err != nil {
		t.Fatal(err)
	}
	s.Send("user", "say hello")
	time.Sleep(20 * time.Millisecond)
	r.until(s, "idle")
	if p := r.model.last().Messages; !strings.Contains(p[len(p)-1].Text, "user: say hello") {
		t.Errorf("prompt: %q", p)
	}
	s.Send("user", "again")
	time.Sleep(50 * time.Millisecond)
	r.until(s, "generating") // the script has no reply left
	if p := r.model.last().Messages; !strings.Contains(p[len(p)-1].Text, "hello") || !strings.Contains(p[len(p)-1].Text, "user: again") {
		t.Errorf("the output is not in the next prompt: %q", p[len(p)-1].Text)
	}
}

// A long job gets a watchdog program, which lets it go on.
func TestWatchdog(t *testing.T) {
	r := newRig(t, "sleep 0.8; echo finished; bittle done", "echo looks fine; bittle ok")
	r.lim.Watchdog = 300 * time.Millisecond
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	time.Sleep(20 * time.Millisecond)
	r.until(s, "idle")
	r.model.mu.Lock()
	defer r.model.mu.Unlock()
	if len(r.model.asked) < 2 || r.model.asked[1].Kind != "watchdog" {
		t.Fatalf("asked: %d", len(r.model.asked))
	}
}

// A refused reply is not run; the model is told why, in the next prompt.
func TestRefusal(t *testing.T) {
	r := newRig(t, "rm -rf nothing", "echo fine; bittle done")
	r.mods = []Module{{Name: "no-rm", Check: func(_ *Session, reply string) string {
		if strings.Contains(reply, "rm ") {
			return "no rm here"
		}
		return ""
	}}}
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	time.Sleep(20 * time.Millisecond)
	r.until(s, "idle")
	if p := r.model.last().Messages; !strings.Contains(p[len(p)-1].Text, "not run: no rm here") {
		t.Errorf("not told: %q", p[len(p)-1].Text)
	}
}

// Requests that keep failing end in a stop the person can see.
func TestFailingModel(t *testing.T) {
	r := newRig(t, "FAIL", "FAIL", "FAIL", "FAIL", "FAIL")
	h := r.open()
	defer h.Close()
	var notes []string
	var mu sync.Mutex
	h.Subscribe(func(e Event) {
		if e.Kind == "note" {
			mu.Lock()
			notes = append(notes, e.Text)
			mu.Unlock()
		}
	})
	s, _ := h.Start("one")
	s.Send("user", "go")
	stopped := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(notes) > 0 && strings.Contains(notes[len(notes)-1], "5 failed requests")
	}
	for end := time.Now().Add(5 * time.Second); !stopped() && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	r.until(s, "idle")
	if !stopped() {
		t.Errorf("notes: %q", notes)
	}
}

// A gate holds the job; while it waits, the kernel's look is answered
// without the model.
func TestGate(t *testing.T) {
	r := newRig(t, "echo ran; bittle done")
	r.lim.Watchdog = 300 * time.Millisecond
	release := make(chan bool)
	r.gate = func(ctx context.Context, _ *Session, program string) (string, bool, error) {
		select {
		case ok := <-release:
			return program, ok, nil
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	time.Sleep(20 * time.Millisecond)
	r.until(s, "approval")
	time.Sleep(700 * time.Millisecond) // past two looks
	r.model.mu.Lock()
	asked := len(r.model.asked)
	r.model.mu.Unlock()
	if asked != 1 {
		t.Errorf("the model was asked %d times while the gate waited", asked)
	}
	release <- true
	r.until(s, "idle")
}

// A host that stops while a job runs reports it as lost when it opens again,
// and no program of it survives.
func TestResume(t *testing.T) {
	r := newRig(t, "echo $$ > pid; sleep 30")
	h := r.open()
	s, _ := h.Start("one")
	s.Send("user", "go")
	time.Sleep(20 * time.Millisecond)
	r.until(s, "running")
	time.Sleep(100 * time.Millisecond)
	h.Close()
	b, _ := os.ReadFile(filepath.Join(r.dir, "pid"))
	var pid int
	fmt.Sscan(string(b), &pid)
	time.Sleep(50 * time.Millisecond)
	if pid == 0 || syscall.Kill(pid, 0) == nil {
		t.Errorf("the job %d still runs", pid)
	}

	r.model.mu.Lock()
	r.model.replies = []string{"echo back; bittle done"}
	r.model.mu.Unlock()
	h = r.open()
	defer h.Close()
	s = h.Session(1)
	for end := time.Now().Add(5 * time.Second); r.model.count() < 2 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	r.until(s, "idle")
	if p := r.model.last().Messages; !strings.Contains(p[len(p)-1].Text, "started again") || !strings.Contains(p[len(p)-1].Text, "lost") {
		t.Errorf("not told: %q", p[len(p)-1].Text)
	}
	if len(r.model.last().Messages) < 3 {
		t.Errorf("the conversation was not kept: %d messages", len(r.model.last().Messages))
	}
}

// A host that stops while a watchdog turn's request is out resumes without a
// panic: the job's end makes the kernel kill a request that died with the old
// host. A session whose Spec failed at load goes the same way on Reconfigure.
func TestResumeWatchdogRequest(t *testing.T) {
	for _, specFails := range []bool{false, true} {
		r := newRig(t, "sleep 30")
		r.lim.Watchdog = 200 * time.Millisecond
		h := r.open()
		s, _ := h.Start("one")
		s.Send("user", "go")
		waitFor(t, "the watchdog request", func() bool { return r.model.count() == 2 && s.State() == "watchdog" })
		h.Close()

		var broken atomic.Bool
		broken.Store(specFails)
		r.model = &script{replies: []string{"echo back; bittle done"}}
		r.lim.Watchdog = 3 * time.Second // no look at the next job
		r.spec = func(*Session) (Spec, error) {
			if broken.Load() {
				return Spec{}, errors.New("no settings")
			}
			return Spec{Model: r.model, Runner: newRunner(t, r.dir), Limits: r.lim}, nil
		}
		h = r.open()
		s = h.Session(1)
		if specFails {
			r.until(s, "broken")
			broken.Store(false)
			s.Reconfigure()
		}
		waitFor(t, "a request", func() bool { return r.model.count() == 1 })
		r.until(s, "idle")
		if p := lastText(r.model.last()); !strings.Contains(p, "started again") || !strings.Contains(p, "lost") {
			t.Errorf("spec fails %v: not told: %q", specFails, p)
		}
		h.Close()
	}
}

// A prompt the model answered before a restart is not asked again after it:
// the next prompt holds only what is new.
func TestAnsweredNotAskedAgain(t *testing.T) {
	r := newRig(t, "echo hello; bittle done")
	h := r.open()
	s, _ := h.Start("one")
	s.Send("user", "the first ask")
	waitFor(t, "the first request", func() bool { return r.model.count() == 1 })
	r.until(s, "idle")
	h.Close()

	r.model = &script{replies: []string{"echo again; bittle done"}}
	h = r.open()
	defer h.Close()
	s = h.Session(1)
	s.Send("user", "the second ask")
	waitFor(t, "a request", func() bool { return r.model.count() == 1 })
	r.until(s, "idle")
	if p := lastText(r.model.last()); !strings.Contains(p, "the second ask") || strings.Contains(p, "the first ask") {
		t.Errorf("the prompt after the restart: %q", p)
	}
	if n := r.model.count(); n != 1 {
		t.Errorf("the model was asked %d times after the restart", n)
	}
}
