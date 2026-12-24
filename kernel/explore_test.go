package kernel

import (
	"fmt"
	"strings"
	"testing"
)

// The exhaustive check: every state step can reach from the zero Session with
// a host that keeps the contract in docs/KERNEL.md. Time is part of the state,
// relative to now, so timers stay bounded.

var small = Config{
	inbox_grace_seconds: 2, inference_silence_seconds: 2, inference_retry_seconds: 1,
	watchdog_default_seconds: 3, watchdog_min_seconds: 1, watchdog_max_seconds: 5, watchdog_program_seconds: 3,
}

const base = 1000 // every explored state is shifted so that now is this

type mode struct {
	name       string
	free_inbox bool // inbox_empty answers both ways at any time, whatever was sent
	give_back  bool // a message counts as waiting until a reply that saw it was run
	timed      bool // also count how long a message and a job go without a look;
	// commands then come only from a program that runs, and never from the monitor
}

// world is what the host knows and the kernel doesn't.
type world struct {
	S                               Session // host and config are left out
	infer_out, infer_killed         bool    // an INFERENCE_DONE is owed
	op_out, op_killed               bool
	wd_out, wd_killed               bool
	monitor                         bool // the watchdog program is the host's own; only when timed
	inbox                           bool // a message waits
	carried                         bool // a message went into a prompt whose reply has not been run
	message_wait, unlooked, no_look int  // only when timed
}

type stub struct {
	*world
	mode   mode
	full   bool // what context_full answers during this step
	empty  bool // what inbox_empty answers, when the inbox is free
	idled  bool
	faults []string
}

func (h *stub) fault(bad bool, what string) {
	if bad {
		h.faults = append(h.faults, what)
	}
}
func (h *stub) infer(kind int) {
	h.fault(h.infer_out, "infer while an inference is out")
	h.fault(kind == OPERATIONAL && h.op_out, "operational inference while a job runs")
	h.infer_out, h.infer_killed = true, false
	h.carried = h.carried || h.inbox
	h.inbox, h.message_wait, h.unlooked = false, 0, 0
}
func (h *stub) resend() {
	h.fault(h.infer_out, "resend while an inference is out")
	h.infer_out, h.infer_killed = true, false
}
func (h *stub) kill_inference() {
	h.fault(!h.infer_out, "kill_inference with none out")
	h.infer_killed = true
}
func (h *stub) new_context(string) { h.full = false }
func (h *stub) run_operational(string) {
	h.fault(h.op_out, "second job")
	h.op_out, h.op_killed, h.carried, h.unlooked = true, false, false, 0
}
func (h *stub) watchdog() {
	h.fault(h.wd_out, "second watchdog program")
	h.fault(!h.op_out, "watchdog program without a job")
	h.wd_out, h.wd_killed = true, false
}
func (h *stub) run_watchdog(string) { h.watchdog(); h.carried = false }
func (h *stub) run_monitor()        { h.watchdog(); h.monitor = h.mode.timed }
func (h *stub) not_run(string)      {} // carried stays: the answer never ran
func (h *stub) kill_operational() {
	h.fault(!h.op_out, "kill_operational with no job")
	h.op_killed = true
}
func (h *stub) kill_watchdog() {
	h.fault(!h.wd_out, "kill_watchdog with none running")
	h.wd_killed = true
}
func (h *stub) inbox_empty() bool {
	if h.mode.free_inbox {
		return h.empty
	}
	return !h.inbox && !(h.mode.give_back && h.carried)
}
func (h *stub) context_full() bool { return h.full }
func (h *stub) idle()              { h.idled = true }

var event_names = []string{"INBOX", "ABORT", "INFERENCE_DONE", "INFERENCE_TIMEOUT", "INFERENCE_PET", "OPERATIONAL_DONE",
	"OPERATIONAL_TIMEOUT", "WATCHDOG_DONE", "WATCHDOG_TIMEOUT", "SET_WATCHDOG", "STOP", "KILL"}

const tick = -1

func describe(e Event, full, empty bool) string {
	if e.kind == tick {
		return "one second passes"
	}
	s := event_names[e.kind]
	if e.failed {
		s += " failed"
	}
	if e.kind == SET_WATCHDOG {
		s += fmt.Sprint(" ", e.seconds)
	}
	if e.from_watchdog {
		s += " from_watchdog"
	}
	if full {
		s += " (context full)"
	}
	return s
}

// events are the ones a host that keeps the contract could deliver now. The
// three commands are always possible: a leftover process can send them late.
func (w world) events(timed bool) []Event {
	es := []Event{{kind: INBOX}, {kind: ABORT}}
	for _, watchdog := range []bool{false, true} {
		if timed && (!watchdog && !w.op_out || watchdog && (!w.wd_out || w.monitor)) {
			continue
		}
		es = append(es, Event{kind: STOP, from_watchdog: watchdog}, Event{kind: KILL, from_watchdog: watchdog})
		for _, n := range []int{0, 2, 9} {
			es = append(es, Event{kind: SET_WATCHDOG, seconds: n, from_watchdog: watchdog})
		}
	}
	es = append(es, w.ends()...)
	if w.infer_out {
		es = append(es, Event{kind: INFERENCE_PET})
	}
	due := false
	for _, t := range []struct{ at, kind int }{{w.S.inference_timeout, INFERENCE_TIMEOUT}, {w.S.operational_timeout, OPERATIONAL_TIMEOUT}, {w.S.watchdog_timeout, WATCHDOG_TIMEOUT}} {
		if t.at != 0 && t.at <= base {
			es, due = append(es, Event{kind: t.kind}), true
		}
	}
	// A due timer and the end of something killed come before time goes on.
	if !due && !(w.infer_out && w.infer_killed) && !(w.op_out && w.op_killed) && !(w.wd_out && w.wd_killed) {
		es = append(es, Event{kind: tick})
	}
	return es
}

func (w world) ends() (es []Event) {
	if w.infer_out {
		es = append(es, Event{kind: INFERENCE_DONE}, Event{kind: INFERENCE_DONE, failed: true})
	}
	if w.op_out {
		es = append(es, Event{kind: OPERATIONAL_DONE})
	}
	if w.wd_out {
		es = append(es, Event{kind: WATCHDOG_DONE})
	}
	return es
}

func (w world) apply(m mode, e Event, full, empty bool) (world, *stub) {
	h := &stub{world: &w, mode: m, full: full, empty: empty}
	s := &w.S
	now := base
	switch e.kind {
	case tick:
		now++
		if m.timed {
			if w.inbox && s.inference == NONE {
				w.message_wait++
			}
			if w.op_out && s.inference == NONE && !w.wd_out {
				w.unlooked++
			}
		}
	case INBOX:
		w.inbox = !m.free_inbox
	case ABORT:
		w.carried = false // the user dropped it
	case INFERENCE_DONE:
		w.infer_out, w.infer_killed = false, false
	case OPERATIONAL_DONE:
		w.op_out, w.op_killed, w.unlooked = false, false, 0
	case WATCHDOG_DONE:
		w.wd_out, w.wd_killed, w.monitor = false, false, false
	}
	if e.kind != tick {
		s.host, s.config = h, small
		s.step(e, now)
		s.host, s.config = nil, Config{}
	}
	// Shift time so that now is base again, and join what can't be told apart.
	oldest := base - small.watchdog_max_seconds - 1
	for _, t := range []*int{&s.inference_timeout, &s.operational_timeout, &s.watchdog_timeout} {
		if *t != 0 {
			*t = max(*t-now+base, base)
		}
	}
	s.operational_start_time = max(s.operational_start_time-now+base, oldest)
	return w, h
}

func (w world) quiet() bool {
	s := w.S
	return s.inference == NONE && !s.operational_running && !s.watchdog_running && !s.output_waiting && !s.aborted
}
func (w world) timer() bool {
	return w.S.inference_timeout != 0 || w.S.operational_timeout != 0 || w.S.watchdog_timeout != 0
}

type explored struct {
	states, steps   int
	found           map[string]string // first trace of each finding
	count           map[string]int
	message, looked int // the longest waits
}

func explore(m mode) explored {
	type origin struct {
		from world
		by   string
	}
	r := explored{found: map[string]string{}, count: map[string]int{}}
	zero := world{}
	zero.S.operational_start_time = base - small.watchdog_max_seconds - 1
	seen := map[world]origin{zero: {}}
	trace := func(w world) string {
		var by []string
		for w != zero {
			o := seen[w]
			by, w = append([]string{o.by}, by...), o.from
		}
		return strings.Join(by, ", ")
	}
	note := func(what string, w world, last string) {
		if r.count[what]++; r.count[what] == 1 {
			r.found[what] = trace(w)
			if last != "" {
				r.found[what] += ", " + last
			}
		}
	}
	for queue := []world{zero}; len(queue) > 0; queue = queue[1:] {
		w := queue[0]
		s := w.S
		if s.operational_running != w.op_out || s.watchdog_running != w.wd_out || w.infer_out != (s.inference != NONE && !s.retry_pending) {
			note("kernel and host disagree about what runs", w, "")
		}
		owed := w.infer_out || w.op_out || w.wd_out
		if !owed && !w.timer() && !(w.quiet() && !w.inbox) {
			note("stuck", w, "")
		}
		if w.op_out && !w.timer() && !w.infer_out && !w.wd_out {
			if w.op_killed {
				note("job runs with no timer, only a kill is out", w, "")
			} else {
				note("job runs unwatched", w, "")
			}
		}
		if w.quiet() && w.carried {
			note("idle with a message unanswered", w, "")
		}
		if !m.free_inbox && !m.timed {
			abort_ends(m, w, func(what, by string) { note(what, w, by) })
		}
		r.message, r.looked = max(r.message, w.message_wait), max(r.looked, w.unlooked)
		if w.message_wait > 60 || w.unlooked > 60 {
			note("a wait without a bound", w, "")
			continue
		}
		for _, e := range w.events(m.timed) {
			for bits := 0; bits < 4; bits++ {
				full, empty := bits&1 != 0, bits&2 != 0
				if (e.kind == tick && bits > 0) || (!m.free_inbox && empty) {
					continue
				}
				next, h := w.apply(m, e, full, empty)
				r.steps++
				by := describe(e, full, empty)
				for _, f := range h.faults {
					note(f, w, by)
				}
				if next.quiet() && !w.quiet() && !h.idled {
					note("went quiet without idle()", w, by)
				}
				if h.idled && !next.quiet() {
					note("idle() while busy", w, by)
				}
				if _, ok := seen[next]; !ok {
					seen[next] = origin{w, by}
					queue = append(queue, next)
				}
			}
		}
	}
	r.states = len(seen)
	return r
}

// abort_ends sends ABORT and then only the ends that are owed, in every order,
// good and failed. The session must be idle then, or, if a message was
// waiting, have asked the model about it.
func abort_ends(m mode, w world, bad func(what, by string)) {
	waiting := w.inbox
	var follow func(w world, by string, idled bool, depth int)
	follow = func(w world, by string, idled bool, depth int) {
		if !w.S.aborted {
			if waiting && !(w.infer_out && w.S.inference != NONE && !w.op_out && !w.wd_out) {
				bad("a message waiting at ABORT was not taken up", by)
			}
			if !waiting && !(w.quiet() && idled) {
				bad("ABORT did not reach idle", by)
			}
			return
		}
		ends := w.ends()
		if len(ends) == 0 || depth > 6 {
			bad("ABORT never settles", by)
		}
		if w.timer() {
			bad("a timer runs after ABORT", by)
		}
		for _, e := range ends {
			next, h := w.apply(m, e, false, false)
			follow(next, by+", "+describe(e, false, false), h.idled, depth+1)
		}
	}
	next, h := w.apply(m, Event{kind: ABORT}, false, false)
	follow(next, "ABORT", h.idled, 0)
}

func TestExplore(t *testing.T) {
	// Findings that docs/KERNEL-NOTES.md describes. Anything else fails.
	known := map[string]map[string]bool{
		"contract as written":        {"job runs with no timer, only a kill is out": true, "idle with a message unanswered": true},
		"inbox answers both ways":    {"job runs with no timer, only a kill is out": true},
		"messages given back":        {"job runs with no timer, only a kill is out": true},
		"messages given back, timed": {"job runs with no timer, only a kill is out": true},
	}
	for _, m := range []mode{
		{name: "contract as written"},
		{name: "inbox answers both ways", free_inbox: true},
		{name: "messages given back", give_back: true},
		{name: "messages given back, timed", give_back: true, timed: true},
	} {
		r := explore(m)
		t.Logf("%s: %d states, %d steps", m.name, r.states, r.steps)
		if m.timed {
			t.Logf("  longest wait of a message with no inference out: %d s (grace %d, watchdog program %d)", r.message, small.inbox_grace_seconds, small.watchdog_program_seconds)
			t.Logf("  longest run of a job with nobody looking: %d s (maximum %d)", r.looked, small.watchdog_max_seconds)
			if r.looked > small.watchdog_max_seconds {
				t.Errorf("a job ran past the watchdog maximum")
			}
		}
		for what, by := range r.found {
			t.Logf("  %s, in %d places, first: %s", what, r.count[what], by)
			if !known[m.name][what] {
				t.Errorf("%s: %s: %s", m.name, what, by)
			}
		}
		for what := range known[m.name] {
			if r.count[what] == 0 {
				t.Errorf("%s: no longer found: %s; correct docs/KERNEL-NOTES.md", m.name, what)
			}
		}
	}
}
