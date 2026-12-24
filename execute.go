package bittle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/desx/bittle/internal/shell"
)

// output collects what a script prints: the start, the end, and how much. How
// much of it shows can lag behind, see session.deliver.
type output struct {
	headMax, tailMax int64

	mu         sync.Mutex
	head, tail []byte
	size       int64 // bytes written so far
	shown      int64 // bytes delivered so far
}

func newOutput(head, tail int64) *output { return &output{headMax: head, tailMax: tail} }

func (o *output) add(b []byte, tail bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if tail {
		o.tail = append(o.tail, b...)
		return
	}
	o.head = append(o.head, b...)
	o.size = max(o.size, int64(len(o.head)))
}

func (o *output) setSize(n int64) {
	o.mu.Lock()
	o.size = max(o.size, n)
	o.mu.Unlock()
}

func (o *output) total() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.size
}

// advance shows up to n bytes more; below 0, all there is.
func (o *output) advance(n int64) (all bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if n < 0 || o.shown+n > o.size {
		o.shown = o.size
	} else {
		o.shown += n
	}
	return o.shown == o.size
}

func (o *output) delivered() int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.shown
}

// visible returns the text delivered so far, as far as it was kept.
func (o *output) visible() []byte {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]byte(nil), o.head[:min(o.shown, int64(len(o.head)))]...)
}

// cut gives at most max bytes: everything, or the start and the end with a
// line between them that says what is missing.
func (o *output) cut(limit int64, file string) (text string, whole bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	have := int64(len(o.head) + len(o.tail))
	if o.size <= limit && have >= o.size {
		return string(o.head) + string(o.tail), true
	}
	half := limit / 2
	head, tail := o.head, o.tail
	if len(tail) == 0 && int64(len(head)) >= o.size {
		tail = head[min(half, int64(len(head))):] // all of it is in head
	} else if have >= o.size {
		tail = append(append([]byte(nil), head[min(half, int64(len(head))):]...), tail...)
	}
	head = head[:min(half, int64(len(head)))]
	if int64(len(tail)) > half {
		tail = tail[int64(len(tail))-half:]
	}
	missing := o.size - int64(len(head)+len(tail))
	return fmt.Sprintf("%s\n[... %d bytes are left out here; all of it is in %s ...]\n%s",
		strings.ToValidUTF8(string(head), ""), missing, file, strings.ToValidUTF8(string(tail), "")), false
}

// result is a done or blocked call.
type result struct{ kind, text string }

// run is a script under way.
type run struct {
	t      *turn
	job    *shell.Job
	out    *output
	file   string
	start  time.Time
	check  bool          // a check script beside the main one
	done   chan struct{} // ended, and all output delivered
	result *result       // guarded by session.mu
	cut    chan struct{} // closed to deliver the rest of the output at once
	killed string        // why it was killed; guarded by session.mu
	once   sync.Once
}

func (r *run) over() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// kill ends a script; why is the exit reason to record.
func (s *session) kill(r *run, why string) {
	s.mu.Lock()
	if r.killed == "" {
		r.killed = why
	}
	s.mu.Unlock()
	r.once.Do(func() { close(r.cut) })
	r.job.Kill()
}

// approval is a script that waits for a person.
type approval struct {
	Turn   int
	Script string
	answer chan decision
}

type decision struct {
	ok     bool
	script string // edited, or ""
	reason string
}

// approve asks the person about a script in approval mode. It returns the
// script to run and the launch entry so far; ok is false if it was rejected.
func (s *session) approve(ctx context.Context, t *turn, script string) (out string, launch map[string]any, ok bool, err error) {
	if !s.settings().on("approval") {
		return script, map[string]any{"approval": "auto"}, true, nil
	}
	a := &approval{Turn: t.n, Script: script, answer: make(chan decision, 1)}
	s.mu.Lock()
	s.approval = a
	s.mu.Unlock()
	s.setState("approval", "", t.n)
	var d decision
	select {
	case d = <-a.answer:
	case <-ctx.Done():
		return "", nil, false, errStopped
	}
	s.mu.Lock()
	s.approval = nil
	s.mu.Unlock()
	switch {
	case !d.ok:
		launch := map[string]any{"approval": "rejected"}
		if d.reason != "" {
			launch["reason"] = d.reason
		}
		_, err := s.e.w.Append(t.path+".launch", launch)
		return "", nil, false, err
	case d.script != "" && d.script != script:
		return d.script, map[string]any{"approval": "edited", "edited": d.script}, true, nil
	}
	return script, map[string]any{"approval": "approved"}, true, nil
}

// decide is the person's answer to a waiting script.
func (s *session) decide(ctx context.Context, d decision) error {
	s.mu.Lock()
	a := s.approval
	s.mu.Unlock()
	if a == nil {
		return fmt.Errorf("no script of %s waits for approval", s.id)
	}
	if d.ok && d.script != "" {
		d.script = strings.ReplaceAll(d.script, "\r\n", "\n")
		err := s.withConn(ctx, func(c *shell.Conn) error {
			problem, err := c.Check(ctx, d.script)
			if err == nil && problem != "" {
				err = errors.New("the edited script has a syntax error: " + problem)
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	select {
	case a.answer <- d:
		return nil
	default:
		return errors.New("this script was decided on already")
	}
}

// launch starts a script and records it.
func (s *session) launch(ctx context.Context, t *turn, script string, entry map[string]any, check bool) (*run, error) {
	set := s.settings()
	half := max(16384, set.num("output.keep")/2, set.num("output.max")/2)
	name := fmt.Sprintf("%s-%d", s.e.clock.Wall().Format("150405"), t.n)
	r := &run{t: t, check: check, out: newOutput(half, half), file: s.folder + "/out/" + name + ".txt",
		done: make(chan struct{}), cut: make(chan struct{})}
	s.mu.Lock()
	if l := s.liveTurns[t.n]; l != nil {
		l.out = r.out
	}
	s.mu.Unlock()
	entry["file"] = r.file
	if _, err := s.e.w.Append(t.path+".launch", entry); err != nil {
		return nil, err
	}
	show := func() { // at full speed, output shows as it comes
		if s.settings().seconds("pace.bash") <= 0 {
			s.showBash(r, -1)
		}
	}
	s.runMu.Lock()
	defer s.runMu.Unlock()
	r.start = s.e.clock.Now()
	err := s.withConn(ctx, func(c *shell.Conn) (err error) {
		r.job, err = c.Run(name, script, half, half,
			func(b []byte, tail bool) { r.out.add(b, tail); show() },
			func(n int64) { r.out.setSize(n); show() })
		return err
	})
	if err != nil {
		return nil, &trouble{"run context: " + err.Error()}
	}
	s.mu.Lock()
	s.runs[r.job.ID] = r
	if !check {
		s.main = r
	}
	s.mu.Unlock()
	go s.deliver(r)
	return r, nil
}

func (s *session) showBash(r *run, n int64) bool {
	all := r.out.advance(n)
	s.tick()
	return all
}

// deliver closes r.done when the script has ended and its output was shown.
// With pace.bash set, the output shows at that speed and the script counts as
// running until all of it has; at full speed nothing here waits.
func (s *session) deliver(r *run) {
	defer close(r.done)
	const tick = 50 * time.Millisecond // real time: how often the numbers move
	owed := 0.0                        // the part of a byte carried over
	for {
		rate := s.settings().seconds("pace.bash")
		var ended <-chan struct{}
		if rate <= 0 {
			ended = r.job.Done()
		}
		t := time.NewTimer(tick)
		select {
		case <-ended:
			t.Stop()
			s.showBash(r, -1)
			return
		case <-r.cut:
			t.Stop()
			<-r.job.Done()
			s.showBash(r, -1)
			return
		case <-t.C:
		}
		if rate <= 0 {
			continue
		}
		owed += rate * tick.Seconds() * s.e.clock.Scale()
		n := int64(owed)
		owed -= float64(n)
		if s.showBash(r, n) {
			select {
			case <-r.job.Done():
				// Nothing is added after Done, so all of it was shown.
				if s.showBash(r, 0) {
					return
				}
			default:
			}
		}
	}
}

// finish records how a script ended and returns the text for the model.
func (s *session) finish(r *run, limit int64) (string, error) {
	set := s.settings()
	took := s.e.clock.Since(r.start)
	res := r.job.Result()
	s.mu.Lock()
	delete(s.runs, r.job.ID)
	if s.main == r {
		s.main = nil
	}
	reason := r.killed
	s.mu.Unlock()
	if reason == "" {
		reason = "ended"
	}
	if res.Lost && reason == "ended" {
		reason = "lost"
	}
	text, whole := r.out.cut(max(set.num("output.keep"), 1), r.file)
	v := map[string]any{"reason": reason, "duration": took.Milliseconds(), "bytes": r.out.total(), "output": text}
	if !res.Lost {
		v["code"] = res.Code
	}
	if !whole {
		v["kept"] = "part"
	}
	if _, err := s.e.w.Append(r.t.path+".exit", v); err != nil {
		return "", err
	}
	return s.ended(r.out, reason, res.Code, took, r.file, limit), nil
}

// ended tells the model how a script ended and what it printed.
func (s *session) ended(o *output, reason string, code int, took time.Duration, file string, limit int64) string {
	how := fmt.Sprintf("ended with exit code %d", code)
	switch reason {
	case "killed":
		how = "was killed"
	case "timeout":
		how = "was killed at the time limit"
	case "lost":
		how = "was cut off: the connection to the run context was lost"
	}
	size := o.total()
	if size == 0 {
		return fmt.Sprintf("[automated] Your script %s after %s. It printed nothing.", how, human(took))
	}
	text, whole := o.cut(limit, file)
	text = strings.ToValidUTF8(text, "�")
	note := ""
	if !whole {
		note = fmt.Sprintf(", more than the %d shown here; grep the file for the rest", limit)
	}
	return fmt.Sprintf("[automated] Your script %s after %s. It printed %d bytes%s. Output file: %s\n\n%s", how, human(took), size, note, file, text)
}

// aside runs a short script with a hard limit: a check, or the rewrite of the
// session document. What it printed is held for the next prompt.
func (s *session) aside(ctx context.Context, t *turn, script string, limit time.Duration, keep int64) (timedOut bool, res *result, err error) {
	script, entry, ok, err := s.approve(ctx, t, script)
	if err != nil {
		return false, nil, err
	}
	if !ok {
		s.hold(rejection(s.lastReason(t)))
		return false, nil, nil
	}
	r, err := s.launch(ctx, t, script, entry, true)
	if err != nil {
		return false, nil, err
	}
	s.setState(s.busyState(t, "bash"), "", t.n)
	timer := s.e.clock.NewTimer(max(limit, 10*time.Millisecond))
	defer timer.Stop()
	select {
	case <-r.done:
	case <-timer.C:
		if timedOut = !r.over(); timedOut {
			s.kill(r, "timeout")
		}
	case <-ctx.Done():
		s.kill(r, "killed")
	}
	select {
	case <-r.done:
	case <-time.After(8 * time.Second): // the far end does not answer
		s.disconnect()
		<-r.done
	}
	text, err := s.finish(r, keep)
	if err != nil {
		return timedOut, nil, err
	}
	if ctx.Err() != nil {
		return timedOut, nil, errStopped
	}
	s.hold(strings.Replace(text, "Your script", "Your "+s.asideName(t)+" script", 1))
	s.mu.Lock()
	defer s.mu.Unlock()
	return timedOut, r.result, nil
}

func (s *session) asideName(t *turn) string {
	if t.kind == "compact" {
		return "document"
	}
	return "check"
}
