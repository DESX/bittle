package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"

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
	text, _ := schemaLines(modules)
	return text
}

// part is where one module's Root, Session or Types sits in the schema: its
// lines from first, counted from 1.
type part struct {
	module, field, text string
	first               int
}

// schemaLines is the schema, and where each module's parts are in it.
func schemaLines(modules []Module) (string, []part) {
	var parts []part
	sections := strings.SplitN(schemaText, "%s", 4)
	var b strings.Builder
	line := 1
	add := func(module, field, text string) {
		if text != "" {
			parts = append(parts, part{module, field, text, line})
		}
		b.WriteString(text)
		line += strings.Count(text, "\n")
	}
	add("", "", sections[0])
	for _, m := range modules {
		add(m.Name, "Root", m.Root)
	}
	add("", "", sections[1])
	for _, m := range modules {
		add(m.Name, "Session", m.Session)
	}
	add("", "", sections[2])
	for _, m := range modules {
		add(m.Name, "Types", m.Types)
	}
	add("", "", sections[3])
	return b.String(), parts
}

// The syntax of a module's schema, for its mistakes.
const schemaSyntax = `A field is "  NAME: TYPE," on a line of its own, such as "  cards: list(card),\n" in Session; ` +
	`a type is "object NAME {", its fields, then "}", such as "object card {\n  title: str,\n  text: text,\n}\n" in Types. ` +
	`TYPE is str, text, num, bool, enum(A, B), list(TYPE), opt(TYPE), or an object's name; "= VALUE" after it gives a default.`

// schemaProblem puts a mistake in the modules' schema, or a record that needs
// a module it was made with, in words that name the module.
func schemaProblem(file string, modules []Module, err error) error {
	var se *trak.SchemaError
	if !errors.As(err, &se) {
		return err
	}
	if path, ok := strings.CutSuffix(se.Msg, " is in the file's schema and can't be dropped"); ok {
		path = strings.TrimPrefix(path, "bittle.")
		if strings.Count(path, ".") <= 1 {
			return fmt.Errorf("host: %s: this record was made with a module that adds %s, which is not in Options.Modules; add it, or use a new file (%w)", file, path, err)
		}
		return fmt.Errorf("host: %s: this record was made with a module whose schema has %s, which no module in Options.Modules has now; add that module as it was, or use a new file (%w)", file, path, err)
	}
	if se.Line == 0 {
		return fmt.Errorf("host: the modules' schema: %w. %s", err, schemaSyntax)
	}
	text, parts := schemaLines(modules)
	lines := strings.Split(text, "\n")
	quote := ""
	if se.Line <= len(lines) {
		quote = lines[se.Line-1]
	}
	for _, p := range parts {
		if n := strings.Count(p.text, "\n"); se.Line >= p.first && (se.Line < p.first+n || se.Line == p.first+n && !strings.HasSuffix(p.text, "\n")) {
			return fmt.Errorf("host: module %q: its %s: %s, at line %d, column %d: %q. %s",
				p.module, p.field, se.Msg, se.Line-p.first+1, se.Column, quote, schemaSyntax)
		}
	}
	return fmt.Errorf("host: the modules' schema: %s, at line %d, column %d of the whole schema: %q. %s", se.Msg, se.Line, se.Column, quote, schemaSyntax)
}

// hostWords are the host's own commands, which no module may take.
var hostWords = []string{"done", "ok", "kill", "watchdog", "post"}

// checkModules refuses a module that takes one of the host's commands, and
// two modules with the same command or word.
func checkModules(modules []Module) error {
	owner := map[string]string{}
	for _, w := range hostWords {
		owner[w] = ""
	}
	for _, m := range modules {
		words := append([]string(nil), m.Words...)
		for w := range m.Commands {
			words = append(words, w)
		}
		sort.Strings(words)
		mine := map[string]bool{}
		for _, w := range words {
			if mine[w] {
				continue // a module may have a word both ways
			}
			mine[w] = true
			o, taken := owner[w]
			switch {
			case taken && o == "" && w == "done" && m.TakesDone:
			case taken && o == "":
				return fmt.Errorf("host: module %q: the command %q is the host's", m.Name, w)
			case taken:
				return fmt.Errorf("host: modules %q and %q both have the command %q", o, m.Name, w)
			}
			owner[w] = m.Name
		}
	}
	return nil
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

// Reading it back. Open reads only what resume needs, whatever the size of
// the record: the last kernel state, the conversation since the last notes,
// what came after the last prompt, and the programs that may still run.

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

// read is trak.Items, counted: a test checks that Open reads little.
func read[T any](l *trak.List, lo, hi uint64) ([]T, error) {
	itemsRead.Add(int64(hi - lo))
	return trak.Items[T](l, lo, hi)
}

var itemsRead atomic.Int64

// last reads the last item of a list, if there is one.
func last[T any](v *trak.View, path string) (x T, ok bool, err error) {
	l, err := v.List(path)
	if err != nil || l.Len() == 0 {
		return x, false, err
	}
	xs, err := read[T](l, l.Len()-1, l.Len())
	if err != nil || len(xs) == 0 {
		return x, false, err
	}
	return xs[0], true, nil
}

// since reads the rows appended after version.
func since[T any](v *trak.View, path string, version uint64) ([]T, error) {
	l, err := v.List(path)
	if err != nil {
		return nil, err
	}
	lo, err := l.After(version)
	if err != nil {
		return nil, err
	}
	return read[T](l, lo, l.Len())
}

// back reads a list from its end, in pieces, until more says no; it returns
// the row of the first item read and what was read, in order.
func back[T any](v *trak.View, path string, more func(x T) bool) (uint64, []T, error) {
	l, err := v.List(path)
	if err != nil {
		return 0, nil, err
	}
	hi := l.Len()
	var got []T
	for hi > 0 {
		lo := hi - min(hi, 64)
		xs, err := read[T](l, lo, hi)
		if err != nil {
			return 0, nil, err
		}
		for i := len(xs) - 1; i >= 0; i-- {
			if !more(xs[i]) {
				return lo + uint64(i), append(xs[i:], got...), nil
			}
		}
		got, hi = append(xs, got...), lo
	}
	return 0, got, nil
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
	k, ok, err := last[kstate](v, at+".kernel")
	if err != nil {
		return err
	}
	if ok {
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
	e, ok, err := last[struct{ Now int }](v, at+".events")
	if err != nil {
		return err
	}
	if ok {
		s.h.base = max(s.h.base, e.Now) // the clock never goes back
	}

	// The conversation: answered prompts since the last notes.
	_, replies, err := back(v, at+".replies", func(r item) bool { return r.Use != "notes" })
	if err != nil {
		return err
	}
	pl, err := v.List(at + ".prompts")
	if err != nil {
		return err
	}
	s.prompts = int(pl.Len())
	first := max(s.prompts-1, 0) // the last prompt, and those the replies answer
	for _, r := range replies {
		first = min(first, max(r.Prompt, 0))
	}
	prompts, err := read[item](pl, uint64(first), pl.Len())
	if err != nil {
		return err
	}
	prompt := func(i int) item { return prompts[i-first] }
	answered := -1
	for _, r := range replies {
		s.tokens = r.Tokens
		if r.Prompt < first || r.Prompt >= s.prompts {
			continue
		}
		s.waited = ""
		switch r.Use {
		case "run", "not_run", "refused":
			s.history = append(s.history, Message{"user", prompt(r.Prompt).Text}, Message{"assistant", r.Text})
			answered, s.asked = r.Prompt, ""
			if r.Use == "run" && r.Prompt == s.prompts-1 {
				s.waited = r.Text // it may wait at the gate still: resume knows
			}
		case "notes":
			answered, s.asked = r.Prompt, opening(r.Text, prompt(r.Prompt).Text)
			s.history, s.tokens = nil, 0
		}
	}
	var sent uint64 // what came later is in no prompt yet
	if s.prompts > 0 {
		p := prompt(s.prompts - 1)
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
	events, err := since[struct{ Kind string }](v, at+".events", sent)
	if err != nil {
		return err
	}
	for _, e := range events {
		if e.Kind == "ABORT" {
			s.waiting = false
		}
	}
	inbox, err := since[item](v, at+".inbox", sent)
	if err != nil {
		return err
	}
	for _, m := range inbox {
		s.inbox = append(s.inbox, m.Source+": "+strings.TrimLeft(indent(m.Text), " "))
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
	lo, err := notes.After(sent)
	if err != nil {
		return err
	}
	itemsRead.Add(int64(notes.Len() - lo))
	err = notes.Range(lo, notes.Len(), func(_ uint64, x any) error {
		leaf, _ := x.(trak.Leaf)
		a, err := leaf.Created()
		untold = append(untold, told{a.Version, leaf.String()})
		return err
	})
	if err != nil {
		return err
	}
	// Of the programs before the last prompt only the last job can have ended
	// after it, or run still: the kernel asks the model only while no
	// watchdog program runs.
	row, programs, err := back(v, at+".programs", func(p item) bool {
		return p.Created.Version > sent || p.Kind != "job"
	})
	if err != nil {
		return err
	}
	pg, err := v.List(at + ".programs")
	if err != nil {
		return err
	}
	s.programs = int(pg.Len())
	for i, p := range programs {
		n := int(row) + i + 1
		files, err := read[string](p.Output, 0, p.Output.Len())
		if err != nil {
			return err
		}
		file := ""
		if len(files) > 0 {
			file = files[0]
		}
		ends, err := read[struct {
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
			r := &program{n: n, kind: p.Kind, file: file, began: s.seen.OperationalStartTime}
			if p.Kind == "job" {
				s.job = r
			} else {
				s.dog = r
			}
		} else if e := ends[len(ends)-1]; e.Created.Version > sent {
			untold = append(untold, told{e.Created.Version, result(p.Kind, n, e.How, e.Seconds, file, e.Tail, e.Bytes)})
		}
	}
	sort.Slice(untold, func(i, j int) bool { return untold[i].version < untold[j].version })
	for _, u := range untold {
		s.fresh = append(s.fresh, u.text)
	}
	return nil
}

// headSize is how much of a lost program's output the host reads for the
// record's head, as shell keeps it.
const headSize = 2000

// lostOutput is the end of a program lost with the host. If its file is on
// this machine, the host reads its size, head and tail: a bounded read of one
// local file. A runner's file elsewhere, such as over SSH, is only named. A
// file older than the program is someone else's, and is not read.
func lostOutput(p *program, shown int) Result {
	r := Result{Why: "lost: the host stopped while it ran"}
	if !filepath.IsAbs(p.file) {
		return r
	}
	f, err := os.Open(p.file)
	if err != nil {
		return r
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.ModTime().UnixMilli() < int64(p.began)-1000 {
		return r
	}
	head := make([]byte, min(info.Size(), headSize))
	tail := make([]byte, min(info.Size(), int64(shown)))
	if _, err := f.ReadAt(head, 0); err != nil {
		return r
	}
	if _, err := f.ReadAt(tail, info.Size()-int64(len(tail))); err != nil {
		return r
	}
	r.Head, r.Tail, r.Size = string(head), string(tail), info.Size()
	return r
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
	again := k.OperationalRunning && s.job == nil && s.waited != "" && s.h.o.Gate != nil
	if !again || k.WatchdogRunning || k.Inference != kernel.None {
		s.tell("The host was stopped and has started again. Programs that ran were ended.")
	}
	go func(pl *place) { // a new runner ends what is left of the old one's programs
		if _, err := pl.get(); err != nil {
			s.h.logf("session %d: %v", s.n, err)
		}
	}(s.place)
	lost := func(p *program) Result { return lostOutput(p, s.lim.Shown) }
	if k.OperationalRunning {
		if again {
			// It waited at the gate, never recorded as a program: it waits again.
			s.hold(s.waited)
			s.setState()
		} else if s.job == nil {
			// It waited at the gate, or was being started: never recorded.
			s.job = &program{kind: "job"}
			s.h.post(func() {
				s.job = nil
				s.tell("Your last program was not run: the host stopped before it started.")
				s.deliver("OPERATIONAL_DONE", s.m.OperationalDone)
			})
		} else {
			p := s.job
			r := lost(p)
			s.h.post(func() { s.ended(p, r) })
		}
	} else {
		s.job = nil
	}
	if k.WatchdogRunning {
		if s.dog == nil {
			s.h.post(func() { s.deliver("WATCHDOG_DONE", s.m.WatchdogDone) })
		} else {
			p := s.dog
			r := lost(p)
			s.h.post(func() { s.ended(p, r) })
		}
	} else {
		s.dog = nil
	}
	if k.Inference != kernel.None && !k.RetryPending {
		// The request died with the old host: nothing to cancel, but the
		// kernel may still kill it, as when the job's end comes first.
		s.out, s.cancel = true, func() {}
		n := s.req
		s.h.post(func() { s.replied(n, reply{err: fmt.Errorf("the host was stopped")}) })
	}
}
