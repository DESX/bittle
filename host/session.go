package host

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/desx/bittle/kernel"
)

// Session is one conversation and its programs. Its fields belong to the
// host's loop, but for state, live and err; its methods may be called from anywhere.
type Session struct {
	h     *Host
	n     int
	m     *kernel.Machine
	seen  kernel.State
	state atomic.Value // string, for State
	new   bool         // Start is recording it

	err        error // the session is stopped for good: no Spec, or no record
	specFailed bool  // err is the Spec's; Reconfigure tries again

	spec   Spec
	lim    Limits
	stale  bool   // Reconfigure was called: ask for the Spec before the next prompt
	retune bool   // new limits for the kernel, after the step that took them
	place  *place // where programs run
	next   *place // the place of a new Spec, from the next job on

	history []Message // answered prompts and their replies
	asked   string    // the last prompt, until its reply is used
	kind    kernel.Kind
	fresh   []string // what the next prompt has to tell
	inbox   []string
	waiting bool // asked holds a message that no program has answered yet
	carried bool // the last reply answers one, unless it is not run
	tokens  int  // context size, as the model reported it
	prompts int  // recorded prompts

	req    int  // the number of the last request
	out    bool // that request is out: its reply has not been handed over
	cancel context.CancelFunc
	reply  reply
	used   string // what the kernel did with the reply

	programs int
	job, dog *program
	gate     context.CancelFunc // a program waits at the gate
	waited   string             // at load: the reply that waited at the gate, if one may have

	mu   sync.Mutex       // guards live, held, and err for Err
	held [2]int           // Held
	live map[int]*program // programs that have a Job, for Output

	fails, same int // failed requests, the same program, in a row
	prev        string
}

type reply struct {
	text   string
	tokens int
	err    error
}

func newSession(h *Host, n int) *Session {
	s := &Session{h: h, n: n, live: map[int]*program{}}
	s.state.Store("idle")
	return s
}

// The public side. Everything goes through the loop.

func (s *Session) Number() int  { return s.n }
func (s *Session) Path() string { return fmt.Sprintf("sessions.%d", s.n-1) }

// Send gives the session a message. from is "user" or a module's name. A
// broken session drops it with a note, and does not record it: check State.
func (s *Session) Send(from, text string) {
	s.h.post(func() {
		if s.err != nil {
			s.note("the message was not taken: " + s.err.Error())
			return
		}
		if from == "user" {
			s.fails, s.same = 0, 0
		}
		s.message(from, text)
	})
}

// Stop ends what runs, as the person's Stop does.
func (s *Session) Stop() {
	s.h.post(func() { s.halt("The user interrupted. What was running was stopped.") })
}

// SetWatchdog sets when the running job is looked at next, from its start.
// With no job it does nothing.
func (s *Session) SetWatchdog(seconds int) {
	s.h.post(func() {
		if s.m.State().OperationalRunning { // else the kernel would arm a timer for no job
			s.deliver("SET_WATCHDOG", func(now int) { s.m.SetWatchdog(seconds*1000, false, now) })
		}
	})
}

// Prefix is the command programs call, such as "bittle".
func (s *Session) Prefix() string { return s.h.prefix }

// Done is the host's done for program n, with text for the "done" event:
// when the program ends, the session waits for the user. It is for a
// module's word that ends a task as done does, such as messaging's blocked.
// It waits for the loop, so it is for Commands, not Check, Started or Events.
func (s *Session) Done(n int, text string) error {
	answer, code := "the host has stopped", 1
	if err := s.h.call(func() { answer, code = s.command(n, "done", []string{text}) }); err == errOnLoop {
		return err
	}
	if code != 0 {
		return errors.New(answer)
	}
	return nil
}

// Reconfigure makes the host ask for the Spec again before the next prompt.
// The model and the limits change from that prompt on, the runner from the
// next job on. A session stopped for want of a Spec tries again at once.
func (s *Session) Reconfigure() {
	s.h.post(func() {
		if !s.specFailed {
			s.stale = true
			return
		}
		if err := s.configure(); err != nil {
			s.setErr(fmt.Errorf("no spec: %w", err))
			s.note(s.err.Error())
			return
		}
		s.setErr(nil)
		s.specFailed = false
		s.setState()
		s.resume()
	})
}

// State is idle, generating, running, watchdog, approval, waiting to retry,
// stopping, or broken: stopped for good, and Err says why.
func (s *Session) State() string { return s.state.Load().(string) }

// Err is why a broken session stopped, or nil.
func (s *Session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// setErr is the one writer of err, on the loop; Err reads it from anywhere.
func (s *Session) setErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

// Append records an item in one of a module's lists of this session. It may
// be called from any goroutine. From a hook, on the loop, the item goes in the
// record group of the hook's task, and its event comes in order; elsewhere it
// is written at once, and its event comes later, after events of later items.
// A broken or closed session records nothing more.
func (s *Session) Append(list string, v any) error {
	h := s.h
	if h.onLoop() {
		if h.append(Event{Session: s.n, Kind: list}, v) == "" {
			if s.err != nil {
				return fmt.Errorf("can't record %s: %w", list, s.err)
			}
			return fmt.Errorf("can't record %s: the host's log says why", list)
		}
		return nil
	}
	if err := s.Err(); err != nil {
		return fmt.Errorf("can't record %s: %w", list, err)
	}
	h.amu.Lock()
	h.nextU++ // from 1: 0 is no key
	u := h.nextU
	h.unsent[u] = h.file.Version() // events told meanwhile stay below this item
	h.amu.Unlock()
	a, err := h.file.Append(s.Path()+"."+list, v)
	if err == nil && h.postQuick(func() {
		h.pending = append(h.pending, told{Event{Session: s.n, Kind: list, Path: a.Path}, a.Version, u})
	}) {
		return nil
	}
	h.amu.Lock()
	delete(h.unsent, u)
	h.amu.Unlock()
	if err != nil {
		return fmt.Errorf("can't record %s: %w", list, err)
	}
	return nil
}

// Output follows program n while it runs. file holds its output, of which
// the host has seen offset bytes; fn gets each part after those, on the
// runner's goroutine, until cancel or the program's end. fn must not block.
// ok is false if program n has no running job. The offset may be off by what
// the program wrote while the host began to follow it.
func (s *Session) Output(n int, fn func(part []byte)) (file string, offset int64, cancel func(), ok bool) {
	s.mu.Lock()
	p := s.live[n]
	s.mu.Unlock()
	if p == nil {
		return "", 0, func() {}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	id := p.nextFan
	p.nextFan++
	p.fans[id] = fn
	return p.file, p.size, func() { p.mu.Lock(); delete(p.fans, id); p.mu.Unlock() }, true
}

func (s *Session) rename(name string) { s.rec("name", name) }

// rec records an item in one of the host's lists of this session.
func (s *Session) rec(list string, v any) string {
	return s.h.append(Event{Session: s.n, Kind: list}, v)
}

// message puts a line in the inbox and tells the kernel.
func (s *Session) message(source, text string) {
	s.inbox = append(s.inbox, source+": "+strings.TrimLeft(indent(text), " "))
	s.rec("inbox", map[string]any{"source": source, "text": text})
	s.deliver("INBOX", s.m.Inbox)
}

// halt is an ABORT with the reason the model is told.
func (s *Session) halt(why string) {
	if s.err != nil {
		return
	}
	if s.State() != "idle" {
		s.tell(why)
	}
	s.waiting = false // the user dropped it; its text stays in the next prompt
	s.deliver("ABORT", s.m.Abort)
}

// tell adds a line from the host to the next prompt.
func (s *Session) tell(text string) {
	s.fresh = append(s.fresh, text)
	s.rec("notes", text)
}

// Note tells the person, not the model: a "note" event, and a line in the
// log. It is for a module that has nowhere else to say something went
// wrong, such as an Append that failed in a hook. It may be called from any
// goroutine.
func (s *Session) Note(text string) {
	if s.h.onLoop() {
		s.note(text)
		return
	}
	s.h.post(func() { s.note(text) })
}

// note tells the person, not the model: an event, and a line in the log.
func (s *Session) note(text string) {
	s.h.emit(Event{Session: s.n, Kind: "note", Text: text})
	s.h.logf("session %d: %s", s.n, text)
}

// deliver gives the kernel one event, recorded before it and with the state
// after it. A piece of a reply is not recorded, and changes no state worth
// keeping: only a timer that a restart does not need.
func (s *Session) deliver(kind string, step func(now int)) {
	if s.err != nil {
		return
	}
	now := s.h.now()
	if kind == "INFERENCE_PET" {
		step(now)
		return
	}
	s.rec("events", map[string]any{"kind": kind, "now": now})
	s.used = ""
	step(now)
	if kind == "INFERENCE_DONE" && s.used == "" {
		if s.reply.err != nil {
			s.record("failed", s.reply.err.Error())
		} else {
			s.record("dropped", s.reply.text)
		}
	}
	if s.retune { // never in the middle of a step
		s.retune = false
		st := s.m.State()
		s.machine()
		s.m.Restore(st)
	}
	s.recordState()
}

// expire delivers the timeouts that are due.
func (s *Session) expire() {
	for s.err == nil {
		now, st := s.h.now(), s.m.State()
		kind := ""
		switch {
		case st.InferenceTimeout != 0 && st.InferenceTimeout <= now:
			kind = "INFERENCE_TIMEOUT"
		case st.OperationalTimeout != 0 && st.OperationalTimeout <= now:
			kind = "OPERATIONAL_TIMEOUT"
		case st.WatchdogTimeout != 0 && st.WatchdogTimeout <= now:
			kind = "WATCHDOG_TIMEOUT"
		default:
			return
		}
		s.deliver(kind, func(now int) { s.m.Expire(now) })
	}
}

// later runs f on the loop after the kernel's step is over: a Driver method
// must not deliver an event itself.
func (s *Session) later(f func()) { s.h.post(f) }

// stateName is what the session is doing, from the kernel's state.
func (s *Session) stateName() string {
	k := s.m.State()
	switch {
	case s.err != nil:
		return "broken"
	case k.Aborted:
		return "stopping"
	case s.gate != nil:
		return "approval"
	case k.RetryPending:
		return "waiting to retry"
	case k.WatchdogRunning, k.Inference == kernel.Watchdog:
		return "watchdog"
	case k.Inference != kernel.None:
		return "generating"
	case k.OperationalRunning:
		return "running"
	}
	return "idle"
}

func (s *Session) setState() {
	if now := s.stateName(); now != s.State() {
		s.state.Store(now)
		s.h.emit(Event{Session: s.n, Kind: "state", Text: now})
	}
}

// spec asks for the Spec, and checks it.
func (s *Session) askSpec() (Spec, error) {
	spec, err := s.h.o.Spec(s)
	if err == nil && (spec.Model == nil || spec.Runner == nil) {
		err = errors.New("the Spec has no Model or no Runner")
	}
	return spec, err
}

// configure takes the first Spec, at start, at load, or after a Spec that
// failed. The kernel's state stays; only its limits change.
func (s *Session) configure() error {
	spec, err := s.askSpec()
	if err != nil {
		return err
	}
	s.spec, s.lim, s.stale = spec, spec.Limits.Defaults(), false
	s.place = s.newPlace()
	var st kernel.State
	if s.m != nil {
		st = s.m.State()
	}
	s.machine()
	s.m.Restore(st)
	return nil
}

// reconfigure takes a new Spec before a prompt, from inside the kernel's
// step: the model and the limits are the new ones from this prompt on, the
// kernel's own times from the next event, the runner from the next job.
func (s *Session) reconfigure() {
	s.stale = false
	spec, err := s.askSpec()
	if err != nil {
		s.note("the new settings could not be used: " + err.Error())
		return
	}
	s.spec, s.lim, s.retune = spec, spec.Limits.Defaults(), true
	s.next = s.newPlace()
}

func ms(d interface{ Milliseconds() int64 }) int { return int(d.Milliseconds()) }

// machine makes the kernel, with the limits of the Spec.
func (s *Session) machine() {
	l := s.lim
	s.m = kernel.NewMachine(kernel.Settings{
		Grace: ms(l.Grace), Silence: ms(l.Silence), Retry: ms(l.Retry),
		WatchdogDefault: ms(l.Watchdog), WatchdogMin: ms(l.WatchdogMin), WatchdogMax: ms(l.WatchdogMax),
		WatchdogProgram: ms(l.Program),
	}, driver{s})
}

func (s *Session) newPlace() *place {
	return &place{make: s.spec.Runner, cfg: RunnerConfig{Session: s.n, Prefix: s.h.prefix, Words: s.h.words, Tail: s.lim.Shown, Commands: s.commands}}
}

// breakDown stops the session for good: what runs is ended, and nothing
// more is delivered.
func (s *Session) breakDown(err error) {
	if s.err != nil {
		return
	}
	stops := s.shutDown()
	s.setErr(err)
	s.note(err.Error())
	s.setState()
	for _, stop := range stops {
		go stop()
	}
}

// shutDown makes the session take no more events, and returns what ends
// what it runs. Those calls may block, so they are for another goroutine.
func (s *Session) shutDown() []func() {
	if s.err == nil {
		s.setErr(errClosed)
	}
	if s.cancel != nil {
		s.cancel()
	}
	if s.gate != nil {
		s.gate()
	}
	var stops []func()
	for _, p := range []*program{s.job, s.dog} {
		if p != nil && p.job != nil {
			stops = append(stops, p.job.Kill)
		}
	}
	for _, pl := range []*place{s.place, s.next} {
		if pl != nil {
			stops = append(stops, pl.close)
		}
	}
	return stops
}

// place is a session's runner, made off the loop when a program first needs it.
type place struct {
	mu     sync.Mutex
	make   func(RunnerConfig) (Runner, error)
	cfg    RunnerConfig
	r      Runner
	closed bool
}

// get makes the runner the first time. It may block: off the loop only.
func (pl *place) get() (Runner, error) {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	if pl.closed {
		return nil, errClosed
	}
	if pl.r == nil {
		r, err := pl.make(pl.cfg)
		if err != nil {
			return nil, err
		}
		pl.r = r
	}
	return pl.r, nil
}

// close ends the runner, if there is one. Off the loop only.
func (pl *place) close() {
	pl.mu.Lock()
	r := pl.r
	pl.r, pl.closed = nil, true
	pl.mu.Unlock()
	if r != nil {
		r.Close()
	}
}
