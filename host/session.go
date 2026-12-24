package host

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/desx/bittle/kernel"
)

// Session is one conversation and its programs. Its fields belong to the
// host's loop; its methods may be called from anywhere.
type Session struct {
	h     *Host
	n     int
	m     *kernel.Machine
	seen  kernel.State
	state atomic.Value // string, for State

	spec   Spec
	lim    Limits
	stale  bool // Reconfigure was called
	runner Runner

	history []Message // answered prompts and their replies
	asked   string    // the last prompt, until its reply is used
	kind    kernel.Kind
	fresh   []string // what the next prompt has to tell
	inbox   []string
	waiting bool // asked holds a message that no program has answered yet
	carried bool // the last reply answers one, unless it is not run
	tokens  int  // context size, as the model reported it
	prompts int  // recorded prompts

	cancel context.CancelFunc
	reply  reply
	used   string // what the kernel did with the reply

	programs int
	job, dog *program
	gate     context.CancelFunc // a program waits at the gate

	fails, same int // failed requests, the same program, in a row
	prev        string
}

type reply struct {
	text   string
	tokens int
	err    error
}

func newSession(h *Host, n int) *Session {
	s := &Session{h: h, n: n}
	s.state.Store("idle")
	return s
}

// The public side. Everything goes through the loop.

func (s *Session) Number() int  { return s.n }
func (s *Session) Path() string { return fmt.Sprintf("sessions.%d", s.n-1) }

// Send gives the session a message. from is "user" or a module's name.
func (s *Session) Send(from, text string) {
	s.h.post(func() {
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
func (s *Session) SetWatchdog(seconds int) {
	s.h.post(func() { s.deliver("SET_WATCHDOG", func(now int) { s.m.SetWatchdog(seconds*1000, false, now) }) })
}

// Reconfigure makes the host ask for the Spec again before the next prompt.
func (s *Session) Reconfigure() { s.h.post(func() { s.stale = true }) }

// State is idle, generating, running, watchdog, approval, waiting to retry or
// stopping.
func (s *Session) State() string { return s.state.Load().(string) }

// Append records an item in one of a module's lists of this session.
func (s *Session) Append(list string, v any) error {
	if s.h.append(s, list, v) == "" {
		return fmt.Errorf("can't record %s", list)
	}
	return nil
}

func (s *Session) rename(name string) { s.h.append(s, "name", name) }

// message puts a line in the inbox and tells the kernel.
func (s *Session) message(source, text string) {
	s.inbox = append(s.inbox, source+": "+strings.TrimLeft(indent(text), " "))
	s.h.append(s, "inbox", map[string]any{"source": source, "text": text})
	s.deliver("INBOX", s.m.Inbox)
}

// halt is an ABORT with the reason the model is told.
func (s *Session) halt(why string) {
	if s.State() != "idle" {
		s.tell(why)
	}
	s.waiting = false // the user dropped it; its text stays in the next prompt
	s.deliver("ABORT", s.m.Abort)
}

// tell adds a line from the host to the next prompt.
func (s *Session) tell(text string) {
	s.fresh = append(s.fresh, text)
	s.h.append(s, "notes", text)
}

// deliver gives the kernel one event, recorded before it and with the state
// after it.
func (s *Session) deliver(kind string, step func(now int)) {
	now := s.h.now()
	if kind != "INFERENCE_PET" {
		s.h.append(s, "events", map[string]any{"kind": kind, "now": now})
	}
	s.used = ""
	step(now)
	if kind == "INFERENCE_DONE" && s.used == "" {
		if s.reply.err != nil {
			s.record("failed", s.reply.err.Error())
		} else {
			s.record("dropped", s.reply.text)
		}
	}
	s.recordState()
}

// expire delivers the timeouts that are due.
func (s *Session) expire() {
	for {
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
		s.h.publish(Event{Session: s.n, Kind: "state", Text: now})
	}
}

// configure asks for the Spec when there is none or it is stale. A runner
// that is replaced is closed once nothing runs on it.
func (s *Session) configure() error {
	spec, err := s.h.o.Spec(s)
	if err != nil {
		return err
	}
	s.spec, s.lim, s.stale = spec, spec.Limits.Defaults(), false
	had := s.m != nil
	var st kernel.State
	if had {
		st = s.m.State()
	}
	s.machine() // the kernel keeps its state; only its limits change
	if had {
		s.m.Restore(st)
	}
	if s.runner != nil && s.job == nil && s.dog == nil {
		s.runner.Close()
		s.runner = nil
	}
	return nil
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

func (s *Session) runnerOf() (Runner, error) {
	if s.runner != nil {
		return s.runner, nil
	}
	r, err := s.spec.Runner(RunnerConfig{Session: s.n, Prefix: s.h.prefix, Words: s.h.words, Tail: s.lim.Shown, Commands: s.commands})
	if err == nil {
		s.runner = r
	}
	return r, err
}

// shutDown ends what runs, when the host closes.
func (s *Session) shutDown() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.gate != nil {
		s.gate()
	}
	for _, p := range []*program{s.job, s.dog} {
		if p != nil && p.job != nil {
			p.job.Kill()
		}
	}
	if s.runner != nil {
		s.runner.Close()
	}
}
