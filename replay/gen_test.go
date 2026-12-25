package replay_test

import (
	"errors"
	"fmt"

	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
)

// The sessions of the corpus are made by the real host and kernel, on the fake
// model, with a runner that only pretends to run bash: a program is lines of
//
//	sleep MS      wait
//	echo TEXT     output
//	bittle ...    call the host, as a program does
//	exit N        end with code N
//
// and anything else, such as the host's monitor, is output and ends at once.

// limits are short, so that every timer fires within a few seconds. The
// replay must be given the same: replay.FromLimits(limits).
var limits = host.Limits{
	Grace: 150 * time.Millisecond, Silence: 1500 * time.Millisecond, Retry: 100 * time.Millisecond,
	Watchdog: 400 * time.Millisecond, WatchdogMin: 100 * time.Millisecond, WatchdogMax: 5 * time.Second,
	Program: 300 * time.Millisecond, Kill: 500 * time.Millisecond,
}

// The flags of bittle-replay for limits.
var limitFlags = []string{"-grace", "150ms", "-silence", "1500ms", "-retry", "100ms", "-watchdog", "400ms",
	"-watchdog-min", "100ms", "-watchdog-max", "5s", "-watchdog-program", "300ms"}

type fakeRunner struct{ c host.RunnerConfig }

type fakeJob struct {
	mu     sync.Mutex
	out    strings.Builder
	done   chan struct{}
	killed chan struct{}
	once   sync.Once
	res    host.Result
}

func runner(c host.RunnerConfig) (host.Runner, error) { return &fakeRunner{c}, nil }

func (r *fakeRunner) Close() error { return nil }

func (r *fakeRunner) Run(n int, program string, _ []string) (host.Job, error) {
	j := &fakeJob{done: make(chan struct{}), killed: make(chan struct{})}
	go func() {
		code := 0
	lines:
		for _, line := range strings.Split(program, "\n") {
			f := strings.Fields(line)
			switch {
			case len(f) == 0:
			case f[0] == "sleep":
				ms, _ := strconv.Atoi(f[1])
				select {
				case <-time.After(time.Duration(ms) * time.Millisecond):
				case <-j.killed:
					code = 137
					break lines
				}
			case f[0] == "echo":
				j.write(strings.Join(f[1:], " ") + "\n")
			case f[0] == r.c.Prefix:
				var out strings.Builder
				r.c.Commands(n, f[1:], strings.NewReader(""), &out)
				j.write(out.String())
			case f[0] == "exit":
				code, _ = strconv.Atoi(f[1])
				break lines
			default:
				j.write(line + "\n")
			}
			select {
			case <-j.killed:
				code = 137
				break lines
			default:
			}
		}
		j.mu.Lock()
		j.res = host.Result{Code: code, Tail: j.out.String(), Size: int64(j.out.Len())}
		j.mu.Unlock()
		close(j.done)
	}()
	return j, nil
}

func (j *fakeJob) write(s string)      { j.mu.Lock(); j.out.WriteString(s); j.mu.Unlock() }
func (j *fakeJob) File() string        { return "/fake/output" }
func (j *fakeJob) Output(func([]byte)) {}
func (j *fakeJob) Size() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return int64(j.out.Len())
}
func (j *fakeJob) Done() <-chan struct{} { return j.done }
func (j *fakeJob) Result() host.Result {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.res
}
func (j *fakeJob) Kill() { j.once.Do(func() { close(j.killed) }) }

// scene is one session: its model, its host limits, and what happens to it.
type scene struct {
	name  string
	model *backend.Fake
	ctx   int                   // host.Limits.Context; the kernel's settings stay the same
	act   func(s *host.Session) // after the first message
	again *backend.Fake         // a second host takes the session over, with this model
}

func step(text string) backend.Step { return backend.Step{Text: text} }

func scenes() []scene {
	return []scene{
		{name: "done", model: backend.NewFake(step("echo hello\nbittle done"))},
		{name: "two turns", model: backend.NewFake(step("echo one"), step("echo two\nbittle done"))},
		{name: "watchdog sets the next look and lets it go on", model: backend.NewFake(
			step("sleep 1500\nbittle done"),
			step("bittle watchdog 1\nbittle ok"))},
		{name: "a message during a job, the watchdog kills it", model: backend.NewFake(
			step("sleep 3000\nbittle done"),
			step("bittle kill"),
			step("echo as you said\nbittle done")),
			act: func(s *host.Session) { time.Sleep(200 * time.Millisecond); s.Send("user", "stop that") }},
		{name: "a failed request is sent again, the reply streams", model: backend.NewFake(
			backend.Step{Err: errors.New("the model is down")},
			backend.Step{Text: "echo ok\nbittle done", Parts: 3, Every: 50 * time.Millisecond})},
		{name: "the user stops a job", model: backend.NewFake(step("sleep 3000\nbittle done")),
			act: func(s *host.Session) { time.Sleep(200 * time.Millisecond); s.Stop() }},
		{name: "compaction", ctx: 1000, model: backend.NewFake(
			backend.Step{Text: "echo big", Tokens: 5000},
			step("notes: the user said hi"),
			step("echo small\nbittle done"))},
		{name: "a silent model", model: backend.NewFake(
			backend.Step{Stall: true},
			step("echo late\nbittle done"))},
		{name: "a watchdog program that runs too long; the user sets the look", model: backend.NewFake(
			step("sleep 2000\nbittle done"),
			step("sleep 1000"),
			step("bittle ok")),
			act: func(s *host.Session) { time.Sleep(50 * time.Millisecond); s.SetWatchdog(1) }},
		{name: "a reply that comes after its job ended", model: backend.NewFake(
			step("sleep 700\nbittle done"),
			backend.Step{Text: "bittle ok", Parts: 2, Every: 400 * time.Millisecond})},
		{name: "the host stops during a job and starts again", model: backend.NewFake(step("sleep 5000\nbittle done")),
			again: backend.NewFake(step("echo back again\nbittle done"))},
	}
}

// record makes the corpus's sessions in a new file.
func record(t testing.TB, file string) {
	t.Helper()
	ss := scenes()
	models := func(second bool) func(s *host.Session) (host.Spec, error) {
		return func(s *host.Session) (host.Spec, error) {
			sc := ss[s.Number()-1]
			m := sc.model
			if second {
				m = sc.again
				if m == nil {
					m = backend.NewFake()
				}
			}
			l := limits
			l.Context = sc.ctx
			return host.Spec{Model: m, Runner: runner, Limits: l}, nil
		}
	}
	quiet := func(string, ...any) {}
	h, err := host.Open(host.Options{File: file, Spec: models(false), Logf: quiet})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	sessions := make([]*host.Session, len(ss))
	for i, sc := range ss {
		s, err := h.Start(sc.name)
		if err != nil {
			t.Fatal(err)
		}
		sessions[i] = s
		s.Send("user", fmt.Sprintf("please do %q", sc.name))
		if sc.act != nil {
			wg.Add(1)
			go func() { defer wg.Done(); sc.act(s) }()
		}
	}
	wg.Wait()
	settle := func(h *host.Host, which func(i int) bool) {
		time.Sleep(300 * time.Millisecond)
		for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			idle := true
			for i, s := range h.Sessions() {
				if which(i) && s.State() != "idle" {
					idle = false
				}
			}
			if idle {
				return
			}
			if time.Now().After(end) {
				t.Fatal("the sessions did not end")
			}
		}
	}
	settle(h, func(i int) bool { return ss[i].again == nil })
	time.Sleep(200 * time.Millisecond) // the ones that go on are in their job
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	for _, sc := range ss {
		sc.model.Close()
	}
	h, err = host.Open(host.Options{File: file, Spec: models(true), Logf: quiet})
	if err != nil {
		t.Fatal(err)
	}
	settle(h, func(int) bool { return true })
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	for _, sc := range ss {
		if sc.again != nil {
			sc.again.Close()
		}
	}
}
