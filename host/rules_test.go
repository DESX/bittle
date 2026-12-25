//go:build unix

package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	trak "github.com/desx/trak/go"
)

// chatFunc is a model made of one function.
type chatFunc func(ctx context.Context, r Request, part func(string)) (Reply, error)

func (f chatFunc) Chat(ctx context.Context, r Request, part func(string)) (Reply, error) {
	return f(ctx, r, part)
}

// events collects what a host tells its subscribers.
type events struct {
	mu   sync.Mutex
	list []Event
}

func listen(h *Host) *events {
	e := &events{}
	h.Subscribe(func(ev Event) { e.mu.Lock(); e.list = append(e.list, ev); e.mu.Unlock() })
	return e
}

func (e *events) texts(kind string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, ev := range e.list {
		if ev.Kind == kind {
			out = append(out, ev.Text)
		}
	}
	return out
}

func (e *events) has(kind, text string) bool {
	for _, t := range e.texts(kind) {
		if strings.Contains(t, text) {
			return true
		}
	}
	return false
}

// count is the number of items in one of session 1's lists.
func count(h *Host, list string) int {
	l, err := h.File().Latest().List("sessions.0." + list)
	if err != nil {
		return -1
	}
	return int(l.Len())
}

// waitFor waits until ok, or fails.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("no %s", what)
}

func lastText(r Request) string { return r.Messages[len(r.Messages)-1].Text }

// Rule 1: a model that ignores its context is given up on after the Kill
// limit, and its late reply is ignored.
func TestKilledModelThatGoesOn(t *testing.T) {
	r := newRig(t)
	r.lim.Kill = 200 * time.Millisecond
	release := make(chan struct{})
	var asked atomic.Int32
	r.chat = chatFunc(func(ctx context.Context, _ Request, _ func(string)) (Reply, error) {
		asked.Add(1)
		<-release // the context is ignored
		return Reply{Text: "echo late > late; bittle done"}, nil
	})
	h := r.open()
	defer h.Close()
	defer close(release)
	ev := listen(h)
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "generating")
	began := time.Now()
	s.Stop()
	r.until(s, "idle")
	if d := time.Since(began); d < 150*time.Millisecond || d > 2*time.Second {
		t.Errorf("idle after %v", d)
	}
	release <- struct{}{}
	time.Sleep(100 * time.Millisecond)
	if s.State() != "idle" || count(h, "programs") != 0 || asked.Load() != 1 {
		t.Errorf("the late reply counted: %s, %d programs, %d requests", s.State(), count(h, "programs"), asked.Load())
	}
	if !ev.has("replies", "") || count(h, "replies") != 1 {
		t.Errorf("replies: %d", count(h, "replies"))
	}
}

// Rule 2: the person's no is told to the model.
func TestGateNo(t *testing.T) {
	r := newRig(t, "echo x; bittle done")
	r.gate = func(context.Context, *Session, string) (string, bool, error) { return "too risky", false, nil }
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	waitFor(t, "second request", func() bool { return r.model.count() == 2 })
	if p := lastText(r.model.last()); !strings.Contains(p, "the user said no. too risky") {
		t.Errorf("not told: %q", p)
	}
	if count(h, "programs") != 0 {
		t.Error("a program ran")
	}
}

// Rule 2: Stop while a program waits for approval cancels the gate.
func TestStopDuringApproval(t *testing.T) {
	r := newRig(t, "echo x; bittle done")
	cancelled := make(chan struct{})
	r.gate = func(ctx context.Context, _ *Session, _ string) (string, bool, error) {
		<-ctx.Done()
		close(cancelled)
		return "", false, ctx.Err()
	}
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "approval")
	s.Stop()
	r.until(s, "idle")
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("the gate was not cancelled")
	}
	if r.model.count() != 1 || count(h, "programs") != 0 {
		t.Errorf("%d requests, %d programs", r.model.count(), count(h, "programs"))
	}
}

// Rule 2: a program the gate edits runs as edited, and the model is told
// what ran.
func TestGateEdited(t *testing.T) {
	r := newRig(t, "echo proposed")
	r.gate = func(_ context.Context, s *Session, _ string) (string, bool, error) {
		if p, n := s.Held(); p != 1 || n != 1 {
			t.Errorf("Held: prompt %d, program %d", p, n)
		}
		return "echo edited", true, nil
	}
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	waitFor(t, "second request", func() bool { return r.model.count() == 2 })
	p := lastText(r.model.last())
	if !strings.Contains(p, "edited your last program") || !strings.Contains(p, "  echo edited") || !strings.Contains(p, "edited\n") {
		t.Errorf("not told: %q", p)
	}
	if text, _ := h.File().Latest().Text("sessions.0.programs.0.text"); text != "echo edited" {
		t.Errorf("the record's program: %q", text)
	}
}

// A job that waited at the gate when the host stopped waits again when it
// opens, with the same prompt; the model hears nothing of the restart.
func TestGateAfterRestart(t *testing.T) {
	r := newRig(t, "echo once")
	r.gate = func(ctx context.Context, _ *Session, _ string) (string, bool, error) {
		<-ctx.Done()
		return "", false, ctx.Err()
	}
	h := r.open()
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "approval")
	h.Close()

	got := make(chan [2]int, 1)
	r.gate = func(_ context.Context, s *Session, program string) (string, bool, error) {
		p, n := s.Held()
		if program != "echo once" {
			t.Errorf("held again: %q", program)
		}
		got <- [2]int{p, n}
		return program, true, nil
	}
	h = r.open()
	defer h.Close()
	select {
	case held := <-got:
		if held != [2]int{1, 1} {
			t.Errorf("Held: %v", held)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the gate was not asked again")
	}
	waitFor(t, "second request", func() bool { return r.model.count() == 2 })
	if p := lastText(r.model.last()); !strings.Contains(p, "Program 1 ended") || strings.Contains(p, "not run") || strings.Contains(p, "started again") {
		t.Errorf("told: %q", p)
	}
}

// A message while the gate waits does not make the host answer looks for
// ever; the model gets it once the program has run.
func TestMessageDuringApproval(t *testing.T) {
	r := newRig(t, "echo ran; bittle done")
	r.lim.Watchdog, r.lim.Grace = 100*time.Millisecond, 50*time.Millisecond
	release := make(chan struct{})
	r.gate = func(ctx context.Context, _ *Session, program string) (string, bool, error) {
		<-release
		return program, true, nil
	}
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "approval")
	s.Send("user", "while you wait")
	time.Sleep(time.Second)
	if n := count(h, "events"); n > 60 {
		t.Errorf("%d events in a second of approval", n)
	}
	if n := count(h, "kernel"); n > 60 {
		t.Errorf("%d kernel states in a second of approval", n)
	}
	if r.model.count() != 1 {
		t.Errorf("the model was asked %d times", r.model.count())
	}
	close(release)
	// A watchdog turn may come first, while the job starts; it carries the
	// message, and its end leads to the operational turn that has both.
	waitFor(t, "the turn after the job", func() bool {
		r.model.mu.Lock()
		defer r.model.mu.Unlock()
		for _, req := range r.model.asked[1:] {
			if p := lastText(req); req.Kind == "operational" && strings.Contains(p, "Program 1 ended") {
				return strings.Contains(p, "user: while you wait") && strings.Contains(p, "ran")
			}
		}
		return false
	})
}

// Rule 4: a full context is replaced by the model's notes, once. Full is
// at the limit itself: the script says 100 tokens.
func TestCompaction(t *testing.T) {
	for _, limit := range []int{50, 100} {
		r := newRig(t, "echo one; bittle done", "NOTES: the user wants one", "echo two; bittle done")
		r.lim.Context = limit
		h := r.open()
		defer h.Close()
		s, _ := h.Start("one")
		s.Send("user", "first")
		waitFor(t, "first answer", func() bool { return r.model.count() == 1 && s.State() == "idle" })
		s.Send("user", "second")
		waitFor(t, "the turn after the notes", func() bool { return r.model.count() == 3 && s.State() == "idle" })
		r.model.mu.Lock()
		asked := append([]Request(nil), r.model.asked...)
		r.model.mu.Unlock()
		if asked[1].Kind != "compaction" || asked[2].Kind != "operational" {
			t.Fatalf("Context %d: kinds: %s, %s", limit, asked[1].Kind, asked[2].Kind)
		}
		if !strings.Contains(lastText(asked[1]), "user: second") {
			t.Errorf("the compaction prompt lacks the message: %q", lastText(asked[1]))
		}
		if p := asked[2]; len(p.Messages) != 1 || !strings.Contains(lastText(p), "the user wants one") || !strings.Contains(lastText(p), "user: second") {
			t.Errorf("after the notes: %d messages, %q", len(p.Messages), lastText(p))
		}
		// The notes answer no message: the prompt after them still holds one.
		if v, err := h.File().Latest().Value("sessions.0.prompts.2.messages"); err != nil || v.String() != "true" {
			t.Errorf("Context %d: the prompt after the notes holds a message: %v %v", limit, v, err)
		}
	}
}

// Rule 7: a reply to a message that the kernel drops leaves the message
// waiting, and the next prompt carries it.
func TestDroppedReplyKeepsMessage(t *testing.T) {
	r := newRig(t)
	r.lim.Grace, r.lim.Kill = 100*time.Millisecond, 3*time.Second
	var calls atomic.Int32
	third := make(chan Request, 1)
	r.chat = chatFunc(func(ctx context.Context, req Request, _ func(string)) (Reply, error) {
		switch calls.Add(1) {
		case 1:
			return Reply{Text: "sleep 0.6; bittle done"}, nil
		case 2: // the watchdog turn: it ignores its context and comes late
			time.Sleep(2500 * time.Millisecond)
			return Reply{Text: "echo late; bittle ok"}, nil
		case 3:
			third <- req
		}
		<-ctx.Done()
		return Reply{}, ctx.Err()
	})
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "running")
	s.Send("user", "the message")
	select {
	case req := <-third:
		var all strings.Builder
		for _, m := range req.Messages {
			all.WriteString(m.Text + "\n")
		}
		if req.Kind != "operational" || !strings.Contains(all.String(), "user: the message") {
			t.Errorf("%s prompt: %q", req.Kind, all.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no third request")
	}
	waitFor(t, "the dropped reply's record", func() bool { return count(h, "replies") >= 2 })
	l, _ := h.File().Latest().List("sessions.0.replies")
	items, _ := trak.Items[item](l, 0, l.Len())
	if len(items) < 2 || items[1].Use != "not_run" {
		t.Errorf("replies: %+v", items)
	}
}

// The same program again: told the third time, stopped at Limits.Same.
func TestSameProgram(t *testing.T) {
	for _, same := range []int{5, 3} {
		r := newRig(t, "echo same", "echo same", "echo same", "echo same", "echo same", "echo same")
		r.lim.Same = same
		h := r.open()
		ev := listen(h)
		s, _ := h.Start("one")
		s.Send("user", "go")
		waitFor(t, "the stop", func() bool { return ev.has("note", "same program") })
		r.until(s, "idle")
		time.Sleep(50 * time.Millisecond)
		if n := r.model.count(); n != same {
			t.Errorf("Same %d: %d requests", same, n)
		}
		// The stopped reply is recorded as refused, and runs nothing.
		l, _ := h.File().Latest().List("sessions.0.replies")
		replies, _ := trak.Items[item](l, 0, l.Len())
		if n := count(h, "programs"); n != same-1 || len(replies) != same || replies[same-1].Use != "refused" {
			t.Errorf("Same %d: %d programs, replies %+v", same, n, replies)
		}
		if same == 5 {
			r.model.mu.Lock()
			p := lastText(r.model.asked[3])
			r.model.mu.Unlock()
			if !strings.Contains(p, "were the same") {
				t.Errorf("no warning: %q", p)
			}
		}
		h.Close()
	}
}

// Reconfigure while a job runs: the next prompt goes to the new model, and
// the Spec is not asked in the middle.
func TestReconfigureWhileBusy(t *testing.T) {
	r := newRig(t)
	a := &script{replies: []string{"sleep 0.4; echo a"}}
	b := &script{replies: []string{"echo b; bittle done"}}
	var mu sync.Mutex
	cur, asked := a, 0
	r.spec = func(*Session) (Spec, error) {
		mu.Lock()
		defer mu.Unlock()
		asked++
		return Spec{Model: cur, Runner: newRunner(t, r.dir), Limits: r.lim}, nil
	}
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "running")
	mu.Lock()
	cur = b
	mu.Unlock()
	s.Reconfigure()
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if asked != 1 {
		t.Errorf("the Spec was asked %d times while the job ran", asked)
	}
	mu.Unlock()
	waitFor(t, "the new model", func() bool { return b.count() == 1 })
	r.until(s, "idle")
	if a.count() != 1 {
		t.Errorf("the old model was asked %d times", a.count())
	}
}

// A Spec that fails at load leaves the session broken, not a panic; a
// Reconfigure that finds one resumes it.
func TestSpecFailsAtLoad(t *testing.T) {
	r := newRig(t, "sleep 30")
	h := r.open()
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "running")
	h.Close()

	var broken atomic.Bool
	broken.Store(true)
	r.model = &script{replies: []string{"echo back; bittle done"}}
	r.spec = func(*Session) (Spec, error) {
		if broken.Load() {
			return Spec{}, errors.New("no settings")
		}
		return Spec{Model: r.model, Runner: newRunner(t, r.dir), Limits: r.lim}, nil
	}
	h = r.open()
	defer h.Close()
	s = h.Session(1)
	if s.State() != "broken" || s.Err() == nil || !strings.Contains(s.Err().Error(), "no settings") {
		t.Fatalf("%s: %v", s.State(), s.Err())
	}
	s.Send("user", "hello?")
	time.Sleep(50 * time.Millisecond)
	if r.model.count() != 0 {
		t.Error("a broken session asked the model")
	}
	broken.Store(false)
	s.Reconfigure()
	waitFor(t, "a request", func() bool { return r.model.count() == 1 })
	r.until(s, "idle")
	if p := lastText(r.model.last()); !strings.Contains(p, "started again") || !strings.Contains(p, "lost") {
		t.Errorf("not told: %q", p)
	}
}

// Session.Output follows a running job; output events carry its number.
func TestOutput(t *testing.T) {
	r := newRig(t, "for i in 1 2 3 4 5; do echo line$i; sleep 0.1; done; bittle done")
	h := r.open()
	defer h.Close()
	ev := listen(h)
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "running")
	var mu sync.Mutex
	var got strings.Builder
	var file string
	waitFor(t, "the job's output", func() bool {
		var ok bool
		file, _, _, ok = s.Output(1, func(b []byte) { mu.Lock(); got.Write(b); mu.Unlock() })
		return ok
	})
	r.until(s, "idle")
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got.String(), "line5") || filepath.Base(file) != "1.out" {
		t.Errorf("output %q, file %q", got.String(), file)
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	for _, e := range ev.list {
		if e.Kind == "output" && e.Program != 1 {
			t.Errorf("output of program %d", e.Program)
		}
	}
}

// A subscriber that falls behind is cut off with "lost"; the host goes on.
func TestSlowSubscriber(t *testing.T) {
	r := newRig(t)
	r.chat = chatFunc(func(ctx context.Context, _ Request, part func(string)) (Reply, error) {
		for i := 0; i < subQueue+100; i++ {
			part("x")
		}
		return Reply{Text: "echo fine; bittle done"}, nil
	})
	h := r.open()
	defer h.Close()
	block := make(chan struct{})
	var lost atomic.Bool
	cancel := h.Subscribe(func(e Event) {
		if e.Kind == "lost" {
			lost.Store(true)
			return
		}
		<-block
	})
	defer cancel()
	s, _ := h.Start("one")
	s.Send("user", "go")
	waitFor(t, "the reply", func() bool { return count(h, "replies") == 1 })
	r.until(s, "idle")
	close(block)
	waitFor(t, "lost", lost.Load)
}

// Crash windows: the record cut after any record, or in the middle of one,
// opens; no message is lost and no empty prompt is sent. Two records: two
// plain turns, and a job that gets a watchdog turn.
func TestCrashWindows(t *testing.T) {
	plain := func(r *rig, h *Host, s *Session) {
		s.Send("user", "first message")
		waitFor(t, "first", func() bool { return r.model.count() == 1 && s.State() == "idle" })
		s.Send("user", "second message")
		waitFor(t, "second", func() bool { return r.model.count() == 2 && s.State() == "idle" })
	}
	watchdog := func(r *rig, h *Host, s *Session) {
		s.Send("user", "first message")
		waitFor(t, "the watchdog turn and the end", func() bool {
			return r.model.count() == 2 && s.State() == "idle" && count(h, "programs") == 3
		})
	}
	r := newRig(t, "echo one; bittle done", "echo two; bittle done")
	crashWindows(t, r, plain)
	r = newRig(t, "sleep 0.6; echo one; bittle done", "echo fine; bittle watchdog 60; bittle ok")
	r.lim.Watchdog = 200 * time.Millisecond
	crashWindows(t, r, watchdog)
}

func crashWindows(t *testing.T, r *rig, scene func(*rig, *Host, *Session)) {
	h := r.open()
	s, _ := h.Start("one")
	scene(r, h, s)
	h.Close()
	whole, err := os.ReadFile(filepath.Join(r.dir, "record.trak"))
	if err != nil {
		t.Fatal(err)
	}
	var cuts []int
	for i := 1; i < len(whole); i++ {
		if whole[i] == '=' && whole[i-1] == '\n' {
			cuts = append(cuts, i, i+5) // after a record, and torn in the next
		}
	}
	cuts = append(cuts, len(whole))
	for _, cut := range cuts {
		c := newRig(t)
		if err := os.WriteFile(filepath.Join(c.dir, "record.trak"), whole[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		c.lim.Retry = 10 * time.Millisecond
		h, err := Open(Options{File: filepath.Join(c.dir, "record.trak"), Spec: func(*Session) (Spec, error) {
			return Spec{Model: c.model, Runner: newRunner(t, c.dir), Limits: c.lim}, nil
		}})
		if err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
		s := h.Session(1)
		if s == nil {
			h.Close()
			continue // cut before the session
		}
		var inbox []string
		l, _ := h.File().Latest().List("sessions.0.inbox")
		for i := uint64(0); l != nil && i < l.Len(); i++ {
			text, _ := h.File().Latest().Text(fmt.Sprintf("sessions.0.inbox.%d.text", i))
			inbox = append(inbox, text)
		}
		// What resume posted, and what that posted, is over after two
		// rounds of the loop: a session still idle then asks nothing.
		h.call(func() {})
		h.call(func() {})
		if s.State() == "idle" && c.model.count() == 0 {
			s.Send("user", "probe")
			inbox = append(inbox, "probe")
		}
		waitFor(t, fmt.Sprintf("a request after a cut at %d", cut), func() bool { return c.model.count() > 0 })
		req := c.model.last()
		var all strings.Builder
		for _, m := range req.Messages {
			all.WriteString(m.Text + "\n")
		}
		if p := lastText(req); strings.TrimSpace(p) == "" || p == "Go on." {
			t.Errorf("cut at %d: an empty prompt: %q", cut, p)
		}
		for _, m := range inbox {
			if !strings.Contains(all.String(), "user: "+m) {
				t.Errorf("cut at %d: %q is lost: %q", cut, m, all.String())
			}
		}
		h.Close()
	}
}

// hangRunner never answers Run until it is released.
type hangRunner struct{ c chan struct{} }

func (r hangRunner) Run(int, string, []string) (Job, error) { <-r.c; return nil, errClosed }
func (r hangRunner) Close() error                           { return nil }

// Rule 1 for a start: a runner that never answers Run, such as an SSH dial
// that hangs, is reported lost after Limits.Start, and the model is told.
func TestRunnerThatNeverAnswers(t *testing.T) {
	r := newRig(t, "echo hi; bittle done")
	r.lim.Start = 200 * time.Millisecond
	hang := hangRunner{make(chan struct{})}
	defer close(hang.c)
	r.spec = func(*Session) (Spec, error) {
		return Spec{Model: r.model, Runner: func(RunnerConfig) (Runner, error) { return hang, nil }, Limits: r.lim}, nil
	}
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	waitFor(t, "the second request", func() bool { return r.model.count() == 2 })
	if p := lastText(r.model.last()); !strings.Contains(p, "Program 1 ended") || !strings.Contains(p, "the runner did not answer") {
		t.Errorf("not told: %q", p)
	}
	if s.State() != "generating" {
		t.Errorf("state %s", s.State())
	}
}

// A job that ends while the host closes: its end is not recorded without
// the kernel's event, so the next Open tells the model one thing, that the
// job was lost, and not also that it ended and was not run.
func TestEndDuringClose(t *testing.T) {
	r := newRig(t, "while [ ! -e go ]; do sleep 0.01; done") // no output: the end is the one task it posts
	h := r.open()
	s, _ := h.Start("one")
	s.Send("user", "go")
	waitFor(t, "the running job", func() bool { return count(h, "programs.0.output") == 1 })
	queued := func(n int) func() bool {
		return func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.queue) == n }
	}
	hold, held := make(chan struct{}), make(chan struct{})
	h.post(func() { close(held); <-hold })
	<-held
	closed := make(chan struct{})
	go func() { h.Close(); close(closed) }()
	waitFor(t, "Close's task", queued(1))
	os.WriteFile(filepath.Join(r.dir, "go"), nil, 0o600)
	waitFor(t, "the end's task", queued(2))
	close(hold)
	<-closed
	if n := count(h, "programs.0.end"); n != 0 {
		t.Errorf("%d ends recorded after the close", n)
	}
	r.model = &script{replies: []string{"echo back; bittle done"}}
	h = r.open()
	defer h.Close()
	waitFor(t, "a request", func() bool { return r.model.count() == 1 })
	p := lastText(r.model.last())
	if !strings.Contains(p, "lost") || strings.Contains(p, "not run") {
		t.Errorf("prompt: %q", p)
	}
}

// Output while the loop is behind waits as one task per program, and its
// events still hold all of it, in order.
func TestOutputCoalesced(t *testing.T) {
	r := newRig(t, "while [ ! -e go ]; do sleep 0.01; done; for i in $(seq 1 3000); do echo $i; done; touch printed; bittle done")
	h := r.open()
	defer h.Close()
	ev := listen(h)
	s, _ := h.Start("one")
	s.Send("user", "go")
	waitFor(t, "the running job", func() bool { return count(h, "programs.0.output") == 1 })
	hold, held := make(chan struct{}), make(chan struct{})
	h.post(func() { close(held); <-hold })
	<-held
	os.WriteFile(filepath.Join(r.dir, "go"), nil, 0o600)
	waitFor(t, "the output", func() bool { _, err := os.Stat(filepath.Join(r.dir, "printed")); return err == nil })
	h.mu.Lock()
	queued := len(h.queue)
	h.mu.Unlock()
	close(hold)
	if queued > 2 {
		t.Errorf("%d tasks queued for the output", queued)
	}
	r.until(s, "idle")
	var want strings.Builder
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&want, "%d\n", i)
	}
	waitFor(t, "every output event", func() bool { return strings.Join(ev.texts("output"), "") == want.String() })
}

// A record that takes nothing more, so that a task is never done, stops
// every session, and a gate's yes after that starts nothing.
func TestRecordRefusesTask(t *testing.T) {
	r := newRig(t, "echo x; bittle done")
	release := make(chan struct{})
	r.gate = func(ctx context.Context, _ *Session, program string) (string, bool, error) {
		<-release // ignores its context
		return program, true, nil
	}
	h := r.open()
	defer h.Close()
	ev := listen(h)
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "approval")
	h.File().Close() // trak now refuses every group without running it
	s.Stop()
	r.until(s, "broken")
	if s.Err() == nil || !ev.has("note", "could not be written") {
		t.Errorf("err %v, notes %q", s.Err(), ev.texts("note"))
	}
	close(release)
	h.call(func() {})
	h.call(func() {})
	if s.job != nil && s.job.job != nil {
		t.Error("the program started")
	}
	if _, err := h.Start("two"); err == nil {
		t.Error("a session started")
	}
}

// The same watchdog program again and again: the stop ends the job too, and
// the stopped reply runs nothing.
func TestSameWatchdogProgram(t *testing.T) {
	r := newRig(t, "sleep 30", "echo w", "echo w", "echo w", "echo w", "echo w")
	r.lim.Watchdog = 200 * time.Millisecond
	h := r.open()
	defer h.Close()
	ev := listen(h)
	s, _ := h.Start("one")
	s.Send("user", "go")
	waitFor(t, "the stop", func() bool { return ev.has("note", "same program") })
	r.until(s, "idle")
	// the job, the monitor, and four watchdog programs
	if n := count(h, "programs"); n != 6 || r.model.count() != 6 {
		t.Errorf("%d programs, %d requests", n, r.model.count())
	}
}

// SetWatchdog with no job arms nothing.
func TestSetWatchdogIdle(t *testing.T) {
	r := newRig(t)
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.SetWatchdog(1)
	h.call(func() {})
	var next int
	h.call(func() { next = s.m.Next() })
	if n := count(h, "events"); n != 0 || next != 0 {
		t.Errorf("%d events, a timer at %d", n, next)
	}
}

// Hooks: Append from Check goes in its group; Close and Start from a hook
// say so instead of waiting for themselves. Events carry a Version that
// never goes down, and reaches every item told.
func TestHooksAndVersions(t *testing.T) {
	r := newRig(t, "echo x; bittle done")
	var closeErr, startErr, appendErr atomic.Value
	h := (*Host)(nil)
	r.mods = []Module{{
		Name:    "probe",
		Session: "  probe: list(str),\n",
		Check: func(s *Session, reply string) string {
			if err := s.Append("probe", "checked"); err != nil {
				appendErr.Store(err)
			}
			return ""
		},
		Events: func(e Event) {
			if e.Kind == "probe" {
				closeErr.Store(h.Close())
				_, err := h.Start("from a hook")
				startErr.Store(err)
			}
		},
	}}
	h = r.open()
	defer h.Close()
	ev := listen(h)
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "idle")
	if err := s.Append("probe", "from outside"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "both probes", func() bool { return count(h, "probe") == 2 && len(ev.texts("probe")) == 2 })
	if appendErr.Load() != nil || closeErr.Load() != errOnLoop || startErr.Load() != errOnLoop {
		t.Errorf("append %v, close %v, start %v", appendErr.Load(), closeErr.Load(), startErr.Load())
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	var last uint64
	for _, e := range ev.list {
		if e.Version < last {
			t.Errorf("%s: version %d after %d", e.Kind, e.Version, last)
		}
		last = e.Version
	}
	if v := h.File().Latest().Version(); last != v {
		t.Errorf("the last event's version is %d, the record's %d", last, v)
	}
}

// hook is a model that calls each before its reply, by request number.
type hook struct {
	*script
	n    atomic.Int64
	each func(n int)
}

func (m *hook) Chat(ctx context.Context, r Request, part func(string)) (Reply, error) {
	m.each(int(m.n.Add(1)))
	return m.script.Chat(ctx, r, part)
}

// A module's message is not the user's: it does not reset the count of the
// same program, so the stop still comes at Limits.Same.
func TestModuleMessageKeepsLimits(t *testing.T) {
	r := newRig(t, "echo same", "echo same", "echo same", "echo same", "echo same")
	r.lim.Same = 3
	var s *Session
	r.chat = &hook{script: r.model, each: func(n int) {
		if n == 2 {
			s.Send("watcher", "a module's note")
			r.h.call(func() {}) // the message is in before the reply
		}
	}}
	h := r.open()
	defer h.Close()
	ev := listen(h)
	s, _ = h.Start("one")
	s.Send("user", "go")
	waitFor(t, "the stop", func() bool { return ev.has("note", "same program") })
	r.until(s, "idle")
	if n := count(h, "programs"); n != 2 {
		t.Errorf("%d programs ran before the stop, want 2", n)
	}
}

// A broken session's record stays as its kernel last saw it: a module's
// Append on the loop is refused and adds nothing, until Reconfigure mends it.
func TestBrokenRecordsNothing(t *testing.T) {
	r := newRig(t, "sleep 30")
	r.mods = []Module{{Name: "probe", Session: "  probe: list(str),\n"}}
	h := r.open()
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "running")
	h.Close()
	r.spec = func(*Session) (Spec, error) { return Spec{}, errors.New("no settings") }
	h = r.open()
	defer h.Close()
	s = h.Session(1)
	r.until(s, "broken")
	var err error
	h.call(func() { err = s.Append("probe", "on the loop") })
	if err == nil || count(h, "probe") != 0 {
		t.Errorf("a broken session recorded: %v, %d items", err, count(h, "probe"))
	}
}

// A Stop while nothing runs stops nothing, so the model is not told of one.
func TestStopWhenIdleTellsNothing(t *testing.T) {
	r := newRig(t, "echo one; bittle done", "echo two; bittle done")
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "first")
	waitFor(t, "the first request", func() bool { return r.model.count() == 1 })
	r.until(s, "idle")
	s.Stop()
	s.Send("user", "second")
	waitFor(t, "the second request", func() bool { return r.model.count() == 2 })
	if p := lastText(r.model.last()); strings.Contains(p, "interrupted") {
		t.Errorf("told of a stop while idle: %q", p)
	}
}
