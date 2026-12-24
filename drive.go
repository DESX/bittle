package bittle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/desx/bittle/kernel"
)

// drive is one run of turns on the kernel: from a message to idle. The kernel
// decides what happens next; drive is its host. Its fields belong to the run's
// goroutine, the one in loop: goroutines that wait for the model or a script
// hand their results to it through post.
type drive struct {
	s    *session
	ctx  context.Context // the run's; ends when the person stops it
	m    *kernel.Machine
	base time.Time // the kernel's time is milliseconds of engine time since this

	events chan func()
	gone   chan struct{} // closed when the run is over: posts after that are dropped

	cancel context.CancelFunc // the inference that is out
	t      *turn              // its turn
	rep    *reply             // its checked reply, once it came
	entry  map[string]any     // how the reply was approved
	main   *run               // the script that runs, once it started
	mainT  *turn
	check  *run
	level  int

	kind     kernel.Kind // of the inference that is out
	carried  bool        // it carried a message
	looking  bool        // a look was asked before the main script had started
	again    bool        // a check reply could not be run: the look is still wanted
	waiting  bool        // a message went into a prompt that no script answered yet
	timedOut int         // checks in a row that ran past their limit
	count    int         // turns since the last message
	bad      int         // replies in a row that could not be run
	aborted  bool
	over     bool    // the kernel said idle
	end      outcome // how the run ends
	halt     *outcome
}

// msec turns an engine duration into the kernel's unit.
func msec(d time.Duration) int { return max(int(d/time.Millisecond), 1) }

func (s *session) loop(ctx context.Context) outcome {
	if err := s.loadConversation(); err != nil {
		return failed(err)
	}
	s.setState("waiting", "", s.lastTurn())
	if err := s.reach(ctx); err != nil {
		return failed(err)
	}
	if _, loud, _ := s.inbox(); !loud {
		return outcome{state: "idle"}
	}
	set := s.settings()
	d := &drive{s: s, ctx: ctx, base: s.e.clock.Now(), events: make(chan func(), 16), gone: make(chan struct{}), end: outcome{state: "idle"}}
	defer close(d.gone)
	const year = 365 * 24 * 3600 * 1000
	d.m = kernel.NewMachine(kernel.Settings{
		Grace:           0,    // a message reaches a busy session at once, as it always did here
		Silence:         year, // the backends have their own limit on silence
		Retry:           1000, // never used: a failed request ends the run in trouble, or is retried by think
		WatchdogDefault: msec(set.duration("watchdog.w1")),
		WatchdogMin:     10,
		WatchdogMax:     year,
		WatchdogProgram: msec(max(set.duration("watchdog.check"), 10*time.Millisecond)),
	}, d)
	s.mu.Lock()
	s.drive = d
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.drive = nil
		s.mu.Unlock()
	}()
	d.m.Inbox(d.now())
	stop := ctx.Done()
	for !d.over {
		var timer <-chan time.Time
		stopTimer := func() {}
		if next := d.m.Next(); next != 0 {
			t := s.e.clock.NewTimer(time.Duration(max(next-d.now(), 0)) * time.Millisecond)
			timer, stopTimer = t.C, func() { t.Stop() }
		}
		d.dbg("wait, next %d", d.m.Next())
		select {
		case f := <-d.events:
			f()
		case <-timer:
		case <-stop:
			stop = nil
			d.abort(nil)
		case <-s.wake:
			if _, loud, _ := s.inbox(); loud && !d.aborted {
				d.m.Inbox(d.now())
			}
		}
		stopTimer()
		for !d.over && d.m.Expire(d.now()) {
		}
	}
	if d.halt != nil {
		return *d.halt
	}
	if ctx.Err() != nil {
		s.loaded = false // the next run must hear what became of the script
		return outcome{state: "idle"}
	}
	return d.end
}

func failed(err error) outcome {
	var tr *trouble
	if errors.As(err, &tr) {
		return outcome{state: "trouble", detail: tr.detail, text: "trouble: " + tr.detail}
	}
	return outcome{state: "trouble", detail: err.Error(), text: "trouble: " + err.Error()}
}

func (d *drive) dbg(f string, a ...any) {
	if os.Getenv("BITTLE_DRIVE_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "drive %d %+v: %s\n", d.now(), d.m.State(), fmt.Sprintf(f, a...))
	}
}

func (d *drive) now() int { return int(d.s.e.clock.Since(d.base) / time.Millisecond) }

// post hands f to the run's goroutine. After the run it is dropped.
func (d *drive) post(f func()) {
	select {
	case d.events <- f:
	case <-d.gone:
	}
}

// later delivers an event after the call it is decided in.
func (d *drive) later(f func(now int)) { go d.post(func() { f(d.now()) }) }

// abort ends the run: with an outcome, or nil when the person stopped it.
func (d *drive) abort(how *outcome) {
	if d.aborted {
		return
	}
	d.aborted, d.halt = true, how
	d.m.Abort(d.now())
}

func (d *drive) fail(err error) {
	if errors.Is(err, errStopped) || d.ctx.Err() != nil {
		d.abort(nil)
		return
	}
	o := failed(err)
	d.abort(&o)
}

// The kernel's host.

func (d *drive) Infer(kind kernel.Kind) {
	d.dbg("Infer")
	s := d.s
	ctx, cancel := context.WithCancel(d.ctx)
	d.cancel, d.rep, d.entry, d.kind = cancel, nil, nil, kind
	msgs, loud, upTo := s.inbox()
	d.carried = loud
	if kind == kernel.Watchdog {
		d.t = d.watchTurn(msgs, upTo)
		d.waiting = d.waiting || loud
		if d.t == nil {
			go d.post(func() { d.m.InferenceDone("", true, d.now()) })
			return
		}
		go d.think(ctx, d.t, kind)
		return
	}
	if loud {
		d.count = 0
	}
	if n := s.settings().num("limits.turns"); n > 0 && int64(d.count) >= n {
		o := outcome{state: "idle", detail: fmt.Sprintf("stopped after %d turns", n), text: fmt.Sprintf("stopped after %d turns (the limit in its settings)", n)}
		d.later(func(now int) { d.abort(&o); d.m.InferenceDone("", true, now) })
		return
	}
	d.count++
	d.waiting = d.waiting || loud
	go func() {
		if s.compact && len(s.conv) > 0 {
			if err := s.compactNow(ctx); err != nil {
				d.post(func() { d.fail(err); d.m.InferenceDone("", true, d.now()) })
				return
			}
			msgs, _, upTo = s.inbox() // the messages waited for the new conversation
		}
		kind, last := "auto", ""
		if len(s.conv) == 0 && s.document != "" {
			kind = "resume"
			if len(msgs) == 0 {
				last = "[automated] Go on from there."
			}
		} else if loud {
			kind = "user"
		}
		t, err := s.newTurn(kind, -1, s.promptText(msgs, last), msgs, upTo)
		if err != nil {
			d.post(func() { d.fail(err); d.m.InferenceDone("", true, d.now()) })
			return
		}
		d.post(func() { d.t = t })
		d.think(ctx, t, kernel.Operational)
	}()
}

// watchTurn makes the prompt of a watchdog or timeout turn about the main
// script.
func (d *drive) watchTurn(msgs []message, upTo uint64) *turn {
	s, main := d.s, d.main
	if main == nil {
		return nil
	}
	set := s.settings()
	kind, about := "watchdog", set["prompts.watchdog"]
	switch {
	case d.timedOut > 0:
		kind, about = "timeout", set["prompts.timeout"]
	case d.again:
		about = "[automated] The check is still wanted: your main script has been running for {{ran}}."
	case hasLoud(msgs):
		about = promptMessageWhileBusy
	}
	check := set.duration("watchdog.check")
	last := fill(about, "cmd", s.e.cfg.Prefix, "ran", human(s.e.clock.Since(main.start)), "limit", human(d.limit()),
		"bytes", fmt.Sprint(main.out.total()), "file", main.file, "check", human(check))
	if seen := main.out.visible(); kind == "watchdog" && len(seen) > 0 && int64(len(seen)) == main.out.total() {
		n := min(int64(len(seen)), set.num("output.watchdog"))
		last += "\nThe end of its output so far:\n" + strings.ToValidUTF8(string(seen[int64(len(seen))-n:]), "")
	}
	t, err := s.newTurn(kind, d.mainT.n, s.promptText(msgs, last), msgs, upTo)
	if err != nil {
		d.fail(err)
		return nil
	}
	return t
}

func hasLoud(msgs []message) bool {
	for _, m := range msgs {
		if !m.quiet {
			return true
		}
	}
	return false
}

// limit is the time a script of the main script's level runs before a look.
func (d *drive) limit() time.Duration {
	return max(d.s.settings().duration(fmt.Sprintf("watchdog.w%d", max(d.level, 1))), 10*time.Millisecond)
}

// think asks the model, checks the reply and, in approval mode, the person.
func (d *drive) think(ctx context.Context, t *turn, kind kernel.Kind) {
	s := d.s
	r, err := s.think(ctx, t)
	var entry map[string]any
	if err == nil && r.problem == "" {
		var ok bool
		r.script, entry, ok, err = s.approve(ctx, t, r.script)
		if err == nil && !ok {
			r.problem = rejection(s.lastReason(t))
			entry = map[string]any{"rejected": true}
		}
	}
	d.post(func() {
		if err != nil {
			s.endTurn(t)
			if !d.aborted {
				d.fail(err)
			}
			d.m.InferenceDone("", true, d.now())
			return
		}
		d.rep, d.entry = r, entry
		if d.carried {
			d.waiting = false // answered, unless the kernel drops it: see NotRun
		}
		d.m.InferenceDone(r.script, false, d.now())
	})
}

// Resend asks again in the same turn. A failed request ends the run in
// trouble, so only a turn without its prompt comes here.
func (d *drive) Resend() {
	ctx, cancel := context.WithCancel(d.ctx)
	d.cancel = cancel
	if d.t == nil {
		go d.post(func() { d.fail(errors.New("a turn could not be made")); d.m.InferenceDone("", true, d.now()) })
		return
	}
	go d.think(ctx, d.t, d.kind)
}

func (d *drive) KillInference() {
	d.dbg("KillInference")
	if d.cancel != nil {
		d.cancel()
	}
}

func (d *drive) NewContext(string) {} // the engine compacts by itself; ContextFull is never true

// refused says whether the reply can't be run; then the model is told why.
// rejected: the person said no, which is not the model's fault. halt: too many
// bad replies in a row end the run.
func (d *drive) refused() (refused, rejected bool, halt *outcome) {
	r := d.rep
	if r == nil || r.problem == "" {
		return false, false, nil
	}
	d.s.endTurn(d.t)
	d.s.hold(r.problem)
	if d.entry != nil && d.entry["rejected"] == true {
		return true, true, nil
	}
	if d.bad++; int64(d.bad) >= max(1, d.s.settings().num("limits.bad_replies")) {
		text := fmt.Sprintf("%d replies in a row could not be run", d.bad)
		halt = &outcome{state: "idle", detail: text, text: text}
	}
	return true, false, halt
}

func (d *drive) RunOperational(string) {
	d.dbg("RunOperational")
	s, t, r := d.s, d.t, d.rep
	if refused, _, halt := d.refused(); refused {
		d.later(func(now int) {
			if halt != nil {
				d.abort(halt)
			}
			d.m.OperationalDone(now)
		})
		return
	}
	d.bad, d.waiting, d.timedOut = 0, false, 0
	d.level, d.mainT = r.level, t
	if n, _, ok := parseStart(r.script, s.e.cfg.Prefix); ok {
		d.level = n // the person may have changed it
	}
	limit := msec(d.limit())
	d.later(func(now int) { d.m.SetWatchdog(limit, false, now) })
	ctx, entry := d.ctx, d.entry
	if entry == nil {
		entry = map[string]any{"approval": "auto"}
	}
	go func() {
		run, err := s.launch(ctx, t, r.script, entry, false)
		if err != nil {
			d.post(func() {
				s.endTurn(t)
				d.fail(err)
				d.m.OperationalDone(d.now())
			})
			return
		}
		d.post(func() {
			d.main = run
			if d.looking {
				d.looking = false
				d.m.WatchdogDone(d.now())
			}
			if d.aborted {
				d.kill(run, "killed")
			} else {
				s.setState("bash", "", t.n)
			}
		})
		<-run.done
		d.post(func() {
			text, err := s.finish(run, s.settings().num("output.max"))
			s.endTurn(t)
			d.main = nil
			if err != nil {
				d.fail(err)
			} else {
				s.hold(text)
			}
			s.mu.Lock()
			res := run.result
			s.mu.Unlock()
			if res != nil {
				d.end = outcome{state: "idle", detail: res.kind + ": " + oneLine(res.text, 200), text: res.kind + ": " + res.text}
			}
			d.m.OperationalDone(d.now())
		})
	}()
}

func (d *drive) RunWatchdog(string) {
	d.dbg("RunWatchdog")
	s, t, r := d.s, d.t, d.rep
	if refused, rejected, halt := d.refused(); refused {
		// Unless the person rejected it, the look is still wanted: without a
		// stop the kernel asks again.
		d.again = !rejected
		d.later(func(now int) {
			if halt != nil {
				d.abort(halt)
			}
			if rejected {
				d.m.Stop(true, now)
			}
			d.m.WatchdogDone(now)
		})
		return
	}
	d.bad, d.waiting, d.again = 0, false, false
	ctx, entry := d.ctx, d.entry
	if entry == nil {
		entry = map[string]any{"approval": "auto"}
	}
	keep := s.settings().num("output.watchdog")
	go func() {
		run, err := s.launch(ctx, t, r.script, entry, true)
		if err != nil {
			d.post(func() {
				s.endTurn(t)
				d.fail(err)
				d.m.WatchdogDone(d.now())
			})
			return
		}
		d.post(func() {
			d.check = run
			if d.aborted {
				d.kill(run, "killed")
			} else {
				s.setState(s.busyState(t, "bash"), "", t.n)
			}
		})
		<-run.done
		d.post(func() {
			text, err := s.finish(run, keep)
			s.endTurn(t)
			d.check = nil
			if err != nil {
				d.fail(err)
				d.m.WatchdogDone(d.now())
				return
			}
			s.hold(strings.Replace(text, "Your script", "Your check script", 1))
			s.mu.Lock()
			timedOut := run.killed == "timeout"
			res := run.result
			s.mu.Unlock()
			if res != nil { // the check ended the run, and killed the main script for it
				d.end = outcome{state: "idle", detail: res.kind + ": " + oneLine(res.text, 200), text: res.kind + ": " + res.text}
			}
			now := d.now()
			if timedOut {
				d.timedOut++
			} else {
				d.timedOut = 0
			}
			if !timedOut || d.timedOut >= 4 {
				d.timedOut = 0
				d.m.SetWatchdog(msec(d.limit()), true, now)
				d.m.Stop(true, now)
			}
			d.m.WatchdogDone(now)
			if d.main != nil && !d.aborted {
				s.setState("bash", "", d.mainT.n)
			}
		})
	}()
}

// RunMonitor is a look at the main script's output. The engine puts the end
// of it in the watchdog prompt itself, so there is nothing to run.
func (d *drive) RunMonitor() {
	d.dbg("RunMonitor")
	if d.main == nil {
		d.looking = true // the look comes when it has started
		return
	}
	d.later(d.m.WatchdogDone)
}

func (d *drive) NotRun(string) {
	d.dbg("NotRun")
	if d.t != nil {
		d.s.endTurn(d.t)
	}
	d.s.hold("[automated] Your last reply was not run: the main script it was about had ended.")
	d.waiting = d.waiting || d.carried
}

func (d *drive) kill(r *run, why string) {
	d.s.kill(r, why)
	go func() {
		select {
		case <-r.done:
		case <-time.After(8 * time.Second): // the far end does not answer
			d.s.disconnect()
		}
	}()
}

func (d *drive) KillOperational() {
	d.dbg("KillOperational")
	if d.main != nil {
		d.kill(d.main, "killed")
	}
}

func (d *drive) KillWatchdog() {
	d.dbg("KillWatchdog")
	if d.check != nil {
		why := "timeout"
		if d.aborted {
			why = "killed"
		}
		d.kill(d.check, why)
	}
}

// InboxEmpty holds a message as waiting until a script has answered it: the
// kernel can drop an inference that carried one (KERNEL_NOTES.md, 1). After a
// stop, what came before it waits for the next message.
func (d *drive) InboxEmpty() bool {
	if d.aborted {
		return true
	}
	_, loud, _ := d.s.inbox()
	return !loud && !d.waiting
}

func (d *drive) ContextFull() bool { return false }

func (d *drive) Idle() {
	d.dbg("Idle")
	d.over = true
}

// scriptSaid tells the kernel what a script called: done or blocked (a stop),
// or kill from a check. It comes from another goroutine.
func (s *session) scriptSaid(stop bool) {
	s.mu.Lock()
	d := s.drive
	s.mu.Unlock()
	if d == nil {
		return
	}
	go d.post(func() {
		if stop {
			d.m.Stop(false, d.now())
		} else {
			d.m.Kill(true, d.now())
		}
	})
}
