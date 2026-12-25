package host

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/desx/bittle/kernel"
)

// driver is the kernel's host for one session. The kernel calls it from inside
// an event; whatever follows is a new event, posted for later.
type driver struct{ s *Session }

func (d driver) Infer(kind kernel.Kind) {
	s := d.s
	if s.stale {
		s.reconfigure()
	}
	s.waiting = s.waiting || len(s.inbox) > 0
	s.fresh, s.inbox = append(s.fresh, s.inbox...), nil
	if kind == kernel.Watchdog && s.job != nil {
		s.fresh = append(s.fresh, watchdogTurn(s.h.prefix, s.job.n, (s.h.now()-s.job.began)/1000, ms(s.lim.Program)/1000))
	}
	if s.asked != "" {
		s.fresh = append([]string{s.asked}, s.fresh...)
	}
	s.asked, s.fresh, s.kind = strings.Join(s.fresh, "\n\n"), nil, kind
	if s.asked == "" {
		s.asked = "Go on."
	}
	s.prompts++
	s.h.append(Event{Session: s.n, Kind: "prompts", Prompt: s.prompts},
		map[string]any{"kind": kind.String(), "messages": s.waiting, "text": s.asked})
	d.Resend()
}

// Resend asks the model what the last Infer asked. Each request has a number;
// only the reply of the last one counts.
func (d driver) Resend() {
	s := d.s
	ask := s.asked
	if s.kind == kernel.Compaction {
		ask += "\n\n" + compactionRequest
	}
	req := Request{
		Kind:      s.kind.String(),
		System:    system(s.h.prefix, s.h.o.Modules, s),
		Messages:  append(append([]Message(nil), s.history...), Message{"user", ask}),
		MaxTokens: s.lim.MaxTokens,
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.req++
	s.out, s.cancel = true, cancel
	n, prompt, model := s.req, s.prompts, s.spec.Model
	go func() {
		r, err := model.Chat(ctx, req, func(part string) {
			s.h.postQuick(func() {
				if n == s.req && s.out {
					s.h.emit(Event{Session: s.n, Kind: "part", Text: part, Prompt: prompt})
					s.deliver("INFERENCE_PET", s.m.InferencePet)
				}
			})
		})
		if err == nil && strings.TrimSpace(r.Text) == "" {
			err = errors.New("the reply is empty")
		}
		if ctx.Err() != nil && err != nil {
			err = errors.New("stopped, by the user or because nothing arrived any more")
		}
		cancel()
		s.h.post(func() { s.replied(n, reply{r.Text, r.Tokens, err}) })
	}()
}

// replied hands the reply of request n to the kernel, unless another request
// has been sent since, or the host has given up on this one.
func (s *Session) replied(n int, r reply) {
	if n != s.req || !s.out {
		return
	}
	s.out = false
	s.reply = r
	if r.err == nil && r.tokens > 0 {
		s.tokens = r.tokens
	}
	// The reply answers the message before the kernel decides on the job's
	// first look, or every job for a message would get a look at the end of
	// the grace. If the reply is dropped, NotRun takes it back.
	s.carried = r.err == nil && s.waiting && s.kind != kernel.Compaction
	if s.carried {
		s.waiting = false
	}
	s.deliver("INFERENCE_DONE", func(now int) { s.m.InferenceDone(r.text, r.err != nil, now) })
	if !s.m.State().RetryPending {
		s.fails = 0
		return
	}
	s.fails++
	if s.fails < s.lim.Fails {
		s.note(fmt.Sprintf("no reply: %v; trying again in %v", r.err, s.lim.Retry))
		return
	}
	why := fmt.Sprintf("The host stopped after %d failed requests in a row. The last one: %v", s.fails, r.err)
	s.note(why)
	s.fails = 0
	s.halt(why)
}

// KillInference cancels the request. A model that ignores its context is
// given up on after the Kill limit, and the request ends as failed
// (ARCHITECTURE.md, 3.3, rule 1).
func (d driver) KillInference() {
	s := d.s
	if !s.out {
		return
	}
	s.cancel()
	n := s.req
	time.AfterFunc(s.lim.Kill, func() {
		s.h.post(func() {
			s.replied(n, reply{err: fmt.Errorf("the model did not stop within %v of being stopped", s.lim.Kill)})
		})
	})
}

// use makes the prompt and its reply part of the conversation.
func (s *Session) use(how string) {
	s.used = how
	s.record(how, s.reply.text)
	s.history = append(s.history, Message{"user", s.asked}, Message{"assistant", s.reply.text})
	s.asked, s.waiting = "", false
}

func (d driver) NewContext(notes string) {
	s := d.s
	s.used = "notes"
	s.record("notes", notes)
	s.history, s.tokens = nil, 0
	s.asked = opening(notes, s.asked) // nobody has answered the prompt yet
	s.note("the context was full and was replaced by the model's notes")
}

func (d driver) RunOperational(text string) {
	s := d.s
	for _, m := range s.h.o.Modules {
		if m.Check == nil {
			continue
		}
		if problem := m.Check(s, text); problem != "" {
			// A refusal is a program that did not run: its problem is its output.
			s.use("refused")
			s.tell("Your last reply was not run: " + problem)
			s.later(func() { s.deliver("OPERATIONAL_DONE", s.m.OperationalDone) })
			return
		}
	}
	if !s.repeated("job", text) {
		s.use("refused") // the stop says why
		s.later(func() { s.deliver("OPERATIONAL_DONE", s.m.OperationalDone) })
		return
	}
	s.use("run")
	if s.h.o.Gate == nil {
		s.job = s.start("job", text)
		return
	}
	s.hold(text)
}

// hold gives a job to the gate, which waits off the loop; a stop cancels it
// (ARCHITECTURE.md, 3.3). Open holds again a job that waited when the host
// stopped.
func (s *Session) hold(text string) {
	ctx, cancel := context.WithCancel(context.Background())
	s.gate = cancel
	s.job = &program{n: 0, kind: "job", began: s.h.now()}
	s.mu.Lock()
	s.held = [2]int{s.prompts, s.programs + 1}
	s.mu.Unlock()
	waiting := s.job
	go func() {
		run, ok, err := s.h.o.Gate(ctx, s, text)
		s.h.post(func() {
			if s.job != waiting || s.err != nil {
				return // stopped meanwhile, and already reported; or closed
			}
			s.gate = nil
			cancel()
			switch {
			case err != nil:
				s.job = nil
				s.tell("Your last program was not run: " + err.Error())
				s.deliver("OPERATIONAL_DONE", s.m.OperationalDone)
			case !ok:
				s.job = nil
				s.tell("Your last program was not run: the user said no. " + run)
				s.deliver("OPERATIONAL_DONE", s.m.OperationalDone)
			default:
				if run != text {
					s.tell("The user edited your last program before it ran. This ran instead:\n" + indent(run))
				}
				s.job = s.start("job", run)
				s.setState()
				if !(driver{s}).InboxEmpty() {
					// InboxEmpty said yes while the gate waited; now the
					// kernel hears of the message.
					s.deliver("INBOX", s.m.Inbox)
				}
			}
		})
	}()
}

// Held is the job that waits at the gate, from the gate's call until its
// end: the prompt its reply answers and the number it gets if it runs, both
// from 1. Elsewhere it may be a job that waited before.
func (s *Session) Held() (prompt, program int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[0], s.held[1]
}

func (d driver) RunWatchdog(text string) {
	s := d.s
	if !s.repeated("watchdog", text) {
		s.use("refused") // the stop says why
		s.later(func() { s.deliver("WATCHDOG_DONE", s.m.WatchdogDone) })
		return
	}
	s.use("run")
	s.dog = s.start("watchdog", text)
}

func (d driver) RunMonitor() {
	s := d.s
	if s.gate != nil || s.job == nil || s.job.job == nil {
		// Nothing runs yet: the look ends at once, and the next is armed.
		s.later(func() {
			s.deliver("STOP", func(now int) { s.m.Stop(true, now) })
			s.deliver("WATCHDOG_DONE", s.m.WatchdogDone)
		})
		return
	}
	s.dog = s.start("monitor", monitor)
}

func (d driver) NotRun(string) {
	s := d.s
	waiting := s.waiting || s.carried
	s.use("not_run")
	s.waiting = waiting // the answer never ran, so the message still needs one
	s.tell("Your last reply was not run: the program it was about had ended.")
}

func (d driver) KillOperational() {
	s := d.s
	if s.gate != nil {
		s.gate()
		s.gate, s.job = nil, nil
		s.tell("Your last program was not run: it was stopped while it waited for approval.")
		s.later(func() { s.deliver("OPERATIONAL_DONE", s.m.OperationalDone) })
		return
	}
	s.kill(s.job)
}

func (d driver) KillWatchdog() { d.s.kill(d.s.dog) }

// InboxEmpty counts a message as waiting until a reply answered it. While a
// program waits at the gate it says yes: a message can't shorten a look that
// the host answers at once, and asking for one would loop. The gate's end
// tells the kernel of the message.
func (d driver) InboxEmpty() bool {
	return d.s.gate != nil || (len(d.s.inbox) == 0 && !d.s.waiting)
}

func (d driver) ContextFull() bool { return d.s.lim.Context > 0 && d.s.tokens >= d.s.lim.Context }

func (d driver) Idle() { d.s.same = 0 }

// repeated keeps a model from sending the same program for ever: it is told
// the third time, and stopped the fifth (Limits.Same), as if the user had.
// It says no for a program that is not to run: the stop follows it, and its
// done must be posted after the stop.
func (s *Session) repeated(kind, program string) bool {
	key := kind + " " + strings.Join(strings.Fields(program), " ")
	if key != s.prev {
		s.prev, s.same = key, 0
	}
	s.same++
	switch {
	case s.same >= s.lim.Same:
		why := fmt.Sprintf("The host stopped you: you sent the same program %d times in a row.", s.same)
		s.note(why)
		s.later(func() { s.halt(why) })
		return false
	case s.same == 3:
		s.tell(fmt.Sprintf("Your last 3 programs were the same, so their output will be the same. Do something else, or end with %s done.", s.h.prefix))
	}
	return true
}
