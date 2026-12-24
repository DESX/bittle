package host

import (
	"fmt"
	"sort"
	"strings"

	"github.com/desx/bittle/kernel"
	trak "github.com/desx/trak/go"
)

// The record: every session, one list per kind. ARCHITECTURE.md, 3.2.
const schemaText = `# Sessions of agents that work in bash: what the kernel was told, what it decided, and every text.

root bittle {
  sessions: list(session),
%s}

object session {
  name: list(str) = "",
  events: list(event),            # every event the kernel got, but pieces of replies
  kernel: list(kernel),           # its state after an event that changed it, never for a piece of a reply; the last is the current one
  inbox: list(message),
  notes: list(text),              # lines from the host to the model
  prompts: list(prompt),
  replies: list(reply),
  programs: list(program),
%s}

object event {
  kind: enum(INBOX, ABORT, INFERENCE_DONE, INFERENCE_TIMEOUT, OPERATIONAL_DONE, OPERATIONAL_TIMEOUT, WATCHDOG_DONE, WATCHDOG_TIMEOUT, SET_WATCHDOG, STOP, KILL),
  now: num,                       # ms since 1970
}

# The kernel's state (kernel.State). Times are ms since 1970, 0 is off. A
# field that has its default is not written, so an item shows what is set.
object kernel {
  aborted: bool = false,
  inference: enum(none, operational, watchdog, compaction) = none,
  inference_timeout: num = 0,
  retry_pending: bool = false,
  operational_running: bool = false,
  operational_start_time: num = 0,
  operational_timeout: num = 0,
  output_waiting: bool = false,
  stop_requested: bool = false,
  watchdog_running: bool = false,
  watchdog_timeout: num = 0,
  watchdog_chain_started: bool = false,
  watchdog_next: num = 0,
  watchdog_stop: bool = false,
  watchdog_kill: bool = false,
}

object message {
  source: str,                    # user, a program, or a module
  text: text,
}

# What was new to the model. The system prompt and the answered prompts before it go along.
object prompt {
  kind: enum(operational, watchdog, compaction),
  messages: bool,                 # it holds a message nobody has answered yet
  text: text,
}

object reply {
  prompt: num,                    # the prompt it answers
  use: enum(run, not_run, refused, notes, dropped, failed),
  tokens: num,                    # context size
  text: text,                     # the reply, or for failed the reason
}

object program {
  kind: enum(job, watchdog, monitor),
  text: text,
  output: list(str),              # the file with its full output, where the runner keeps it, once it started
  end: list(end),
}

object end {
  how: str,
  code: num,
  seconds: num,
  bytes: num,                     # of output
  head: text,                     # its first bytes
  tail: text,                     # its last bytes
}
%s`

func schema(modules []Module) string {
	var root, session, types strings.Builder
	for _, m := range modules {
		root.WriteString(m.Root)
		session.WriteString(m.Session)
		types.WriteString(m.Types)
	}
	return fmt.Sprintf(schemaText, root.String(), session.String(), types.String())
}

// kstate is kernel.State as the record holds it.
type kstate struct {
	Aborted              bool
	Inference            string
	InferenceTimeout     int  `trak:"inference_timeout"`
	RetryPending         bool `trak:"retry_pending"`
	OperationalRunning   bool `trak:"operational_running"`
	OperationalStartTime int  `trak:"operational_start_time"`
	OperationalTimeout   int  `trak:"operational_timeout"`
	OutputWaiting        bool `trak:"output_waiting"`
	StopRequested        bool `trak:"stop_requested"`
	WatchdogRunning      bool `trak:"watchdog_running"`
	WatchdogTimeout      int  `trak:"watchdog_timeout"`
	WatchdogChainStarted bool `trak:"watchdog_chain_started"`
	WatchdogNext         int  `trak:"watchdog_next"`
	WatchdogStop         bool `trak:"watchdog_stop"`
	WatchdogKill         bool `trak:"watchdog_kill"`
}

var kinds = []string{"none", "operational", "watchdog", "compaction"}

func (s *Session) recordState() {
	k := s.m.State()
	if k != s.seen {
		s.seen = k
		s.rec("kernel", kstate{k.Aborted, kinds[k.Inference], k.InferenceTimeout, k.RetryPending,
			k.OperationalRunning, k.OperationalStartTime, k.OperationalTimeout, k.OutputWaiting, k.StopRequested,
			k.WatchdogRunning, k.WatchdogTimeout, k.WatchdogChainStarted, k.WatchdogNextSeconds, k.WatchdogStop, k.WatchdogKill})
	}
	s.setState()
}

func (s *Session) record(use, text string) {
	s.h.append(Event{Session: s.n, Kind: "replies", Prompt: s.prompts},
		map[string]any{"prompt": s.prompts - 1, "use": use, "tokens": s.tokens, "text": text})
}

// Reading it back.

type item struct {
	Created  trak.Append `trak:",created"`
	Source   string
	Kind     string
	Text     string
	Output   *trak.List
	Prompt   int
	Use      string
	Tokens   int
	Messages bool
	End      *trak.List
}

func list[T any](v *trak.View, path string) ([]T, error) {
	l, err := v.List(path)
	if err != nil {
		return nil, err
	}
	return trak.Items[T](l, 0, l.Len())
}

// load builds the sessions again from the file.
func (h *Host) load() error {
	v := h.file.Latest()
	l, err := v.List("sessions")
	if err != nil {
		return err
	}
	for n := 1; n <= int(l.Count()); n++ {
		s := newSession(h, n)
		if err := s.load(v); err != nil {
			return fmt.Errorf("session %d: %w", n, err)
		}
		h.sessions = append(h.sessions, s)
	}
	return nil
}

func (s *Session) load(v *trak.View) error {
	at := s.Path()
	if err := s.configure(); err != nil {
		// Loaded as it was, but stopped: Reconfigure tries the Spec again.
		s.setErr(fmt.Errorf("no spec: %w", err))
		s.specFailed = true
		s.lim = Limits{}.Defaults()
		s.machine()
		s.h.logf("session %d: %v", s.n, s.err)
	}
	states, err := list[kstate](v, at+".kernel")
	if err != nil {
		return err
	}
	if len(states) > 0 {
		k := states[len(states)-1]
		st := kernel.State{Aborted: k.Aborted, InferenceTimeout: k.InferenceTimeout, RetryPending: k.RetryPending,
			OperationalRunning: k.OperationalRunning, OperationalStartTime: k.OperationalStartTime, OperationalTimeout: k.OperationalTimeout,
			OutputWaiting: k.OutputWaiting, StopRequested: k.StopRequested, WatchdogRunning: k.WatchdogRunning,
			WatchdogTimeout: k.WatchdogTimeout, WatchdogChainStarted: k.WatchdogChainStarted, WatchdogNextSeconds: k.WatchdogNext,
			WatchdogStop: k.WatchdogStop, WatchdogKill: k.WatchdogKill}
		for i, name := range kinds {
			if k.Inference == name {
				st.Inference = kernel.Kind(i)
			}
		}
		s.m.Restore(st)
		s.seen = st
	}
	events, err := list[struct {
		Now int
	}](v, at+".events")
	if err != nil {
		return err
	}
	if len(events) > 0 {
		s.h.base = max(s.h.base, events[len(events)-1].Now) // the clock never goes back
	}

	// The conversation: answered prompts since the last notes.
	prompts, err := list[item](v, at+".prompts")
	if err != nil {
		return err
	}
	replies, err := list[item](v, at+".replies")
	if err != nil {
		return err
	}
	answered := -1
	for _, r := range replies {
		s.tokens = r.Tokens
		if r.Prompt < 0 || r.Prompt >= len(prompts) {
			continue
		}
		switch r.Use {
		case "run", "not_run", "refused":
			s.history = append(s.history, Message{"user", prompts[r.Prompt].Text}, Message{"assistant", r.Text})
			answered, s.asked = r.Prompt, ""
		case "notes":
			answered, s.asked = r.Prompt, opening(r.Text, prompts[r.Prompt].Text)
			s.history, s.tokens = nil, 0
		}
	}
	s.prompts = len(prompts)
	var sent uint64 // what came later is in no prompt yet
	if s.prompts > 0 {
		p := prompts[s.prompts-1]
		sent = p.Created.Version
		if answered < s.prompts-1 {
			s.asked, s.waiting = p.Text, p.Messages
		}
		for i, name := range kinds {
			if p.Kind == name {
				s.kind = kernel.Kind(i)
			}
		}
	}
	err = s.h.file.Changes(sent, v.Version(), at+".events", func(a trak.Append) error {
		kind, err := v.Text(a.Path + ".kind")
		if kind == "ABORT" {
			s.waiting = false
		}
		return err
	})
	if err != nil {
		return err
	}
	inbox, err := list[item](v, at+".inbox")
	if err != nil {
		return err
	}
	for _, m := range inbox {
		if m.Created.Version > sent {
			s.inbox = append(s.inbox, m.Source+": "+strings.TrimLeft(indent(m.Text), " "))
		}
	}

	// Notes and ends that no prompt has told yet, in their order; and the
	// programs that were running.
	type told struct {
		version uint64
		text    string
	}
	var untold []told
	notes, err := v.List(at + ".notes")
	if err != nil {
		return err
	}
	err = notes.Range(0, notes.Len(), func(_ uint64, x any) error {
		leaf, _ := x.(trak.Leaf)
		a, err := leaf.Created()
		if a.Version > sent {
			untold = append(untold, told{a.Version, leaf.String()})
		}
		return err
	})
	if err != nil {
		return err
	}
	programs, err := list[item](v, at+".programs")
	if err != nil {
		return err
	}
	s.programs = len(programs)
	for i, p := range programs {
		files, err := trak.Items[string](p.Output, 0, p.Output.Len())
		if err != nil {
			return err
		}
		file := ""
		if len(files) > 0 {
			file = files[0]
		}
		ends, err := trak.Items[struct {
			Created trak.Append `trak:",created"`
			How     string
			Seconds int
			Bytes   int64
			Tail    string
		}](p.End, 0, p.End.Len())
		if err != nil {
			return err
		}
		if len(ends) == 0 {
			r := &program{n: i + 1, kind: p.Kind, file: file, began: s.seen.OperationalStartTime}
			if p.Kind == "job" {
				s.job = r
			} else {
				s.dog = r
			}
		} else if e := ends[len(ends)-1]; e.Created.Version > sent {
			untold = append(untold, told{e.Created.Version, result(p.Kind, i+1, e.How, e.Seconds, file, e.Tail, e.Bytes)})
		}
	}
	sort.Slice(untold, func(i, j int) bool { return untold[i].version < untold[j].version })
	for _, u := range untold {
		s.fresh = append(s.fresh, u.text)
	}
	return nil
}

// resume tells the kernel that what was in flight is over. The job comes
// first: with it gone the kernel wants no more looks at it. The runner kills
// what is left of its programs when it starts, which is now. A message that
// came while nothing was in flight is delivered again.
func (s *Session) resume() {
	s.state.Store(s.stateName())
	if s.err != nil {
		return // broken: resumed when Reconfigure finds a Spec
	}
	k := s.m.State()
	if !k.OperationalRunning && !k.WatchdogRunning && k.Inference == kernel.None {
		s.job, s.dog = nil, nil
		if len(s.inbox) > 0 && !k.Aborted {
			s.h.post(func() { s.deliver("INBOX", s.m.Inbox) })
		}
		return
	}
	s.tell("The host was stopped and has started again. Programs that ran were ended.")
	go func(pl *place) { // a new runner ends what is left of the old one's programs
		if _, err := pl.get(); err != nil {
			s.h.logf("session %d: %v", s.n, err)
		}
	}(s.place)
	lost := Result{Why: "lost: the host stopped while it ran"}
	if k.OperationalRunning {
		if s.job == nil {
			// It waited at the gate, or was being started: never recorded.
			s.job = &program{kind: "job"}
			s.h.post(func() {
				s.job = nil
				s.tell("Your last program was not run: the host stopped before it started.")
				s.deliver("OPERATIONAL_DONE", s.m.OperationalDone)
			})
		} else {
			p := s.job
			s.h.post(func() { s.ended(p, lost) })
		}
	} else {
		s.job = nil
	}
	if k.WatchdogRunning {
		if s.dog == nil {
			s.h.post(func() { s.deliver("WATCHDOG_DONE", s.m.WatchdogDone) })
		} else {
			p := s.dog
			s.h.post(func() { s.ended(p, lost) })
		}
	} else {
		s.dog = nil
	}
	if k.Inference != kernel.None && !k.RetryPending {
		s.out = true
		n := s.req
		s.h.post(func() { s.replied(n, reply{err: fmt.Errorf("the host was stopped")}) })
	}
}
