// Package messaging is talk with a chat window: every reply opens with the
// start call, which carries a message for the person, and programs add more
// with chat, done and blocked. docs/ARCHITECTURE.md, section 4, is its
// contract.
package messaging

import (
	"fmt"
	"strings"
	"sync"

	"github.com/desx/bittle/host"
)

// Levels are the default watchdog times of the start call's LEVEL 1 to 4,
// in seconds: when a job of that level is first looked at. They are the old
// engine's.
func Levels() [4]int { return [4]int{10, 30, 120, 240} }

// Options set up messaging; the zero value is the defaults.
type Options struct {
	Levels [4]int // the watchdog time of each LEVEL, in seconds; zero: Levels()
}

// Message is one item of a session's messages list. Its time is the one trak
// records with each append.
type Message struct {
	// Who is always agent for now. It stays so the record says who speaks
	// on its own, and a later speaker, such as another module, needs no
	// new schema.
	Who      string `trak:"who"`
	Kind     string `trak:"kind"`     // start, chat, done or blocked; done and blocked end the task
	Text     string `trak:"text"`     // what the person reads
	Program  int    `trak:"program"`  // the program it came from, from 1
	Prompt   int    `trak:"prompt"`   // the prompt that program answers, from 1; 0: not known
	Watchdog bool   `trak:"watchdog"` // from a watchdog program
}

// Read is the message that e, an event of a session's messages list, tells
// of, read from h's record: for an application that shows them. ok is false
// for any other event; err says why a message could not be read.
func Read(h *host.Host, e host.Event) (m Message, ok bool, err error) {
	if e.Kind != "messages" {
		return m, false, nil
	}
	o, err := h.File().Latest().Object(e.Path)
	if err == nil {
		err = o.Decode(&m)
	}
	return m, true, err
}

const schemaSession = "  messages: list(agent_message),  # what the agent said to the person\n"

const schemaTypes = `
# A message of the agent for the person. Its time is the append's.
object agent_message {
  who: str = "agent",
  kind: enum(start, chat, done, blocked),  # done and blocked end the task: the last message
  text: text,
  program: num,                   # the program it came from
  prompt: num = 0,                # the prompt that program answers; 0: not known, as for a chat from a program that has ended
  watchdog: bool = false,         # from a watchdog program
}
`

const prompt = `The user talks with you in a chat window. They read only your messages, not your programs or what they print: so talk to them with these messages, not with echo. Every reply opens with the start call, on its first line:

{P} start LEVEL "message"

The message tells the user in one line what this program does. It is read before the program runs, so write it plainly, without $ or $(...). LEVEL says how long the program may take: 1 up to %d s, 2 up to %d s, 3 up to %d s, 4 up to %d s. A program still running then is not stopped; you get a watchdog turn. A reply without the start call on its first line is not run, and you are told why.

More messages:
  {P} chat TEXT     a message to the user from the middle of a program; any number. A TEXT of - is read from standard input, such as a heredoc.
  {P} done TEXT     you are finished: TEXT is your last message, with the result itself in it, never "see above".
  {P} blocked TEXT  you can't go on without the user: TEXT is your question. The task ends with it, as with done.
A reply that is only {P} done TEXT or {P} blocked TEXT needs no start call. To "how many files are here?" a whole reply would be:

{P} start 1 "Counting the files"
{P} done "There are $(ls | wc -l) files here."

A watchdog reply needs no start call. If the user wrote while a program runs, answer in the watchdog program with {P} chat, and let the program go on unless the message asks you to stop it. For example: {P} chat "The build is half done."; {P} ok`

type key struct{ session, program int }

type state struct {
	levels [4]int
	// ending is held across a done's or blocked's Session.Done, which comes
	// back only after its done event is told, so kind always names the call
	// whose event comes.
	ending   sync.Mutex
	mu       sync.Mutex
	sessions map[int]*host.Session
	prompt   map[int]int    // a session's last reply: the prompt it answers
	prompts  map[int][]int  // a session's programs, from 1: the prompt each answers
	starts   map[key]string // a job's start message, until its program is recorded
	kind     map[key]string // done or blocked, while its Session.Done runs
}

// Module is messaging with the defaults, for host.Options.Modules.
func Module() host.Module { return New(Options{}) }

// New is messaging with o, for host.Options.Modules.
func New(o Options) host.Module {
	if o.Levels == ([4]int{}) {
		o.Levels = Levels()
	}
	lv := o.Levels
	m := &state{levels: lv, sessions: map[int]*host.Session{}, prompt: map[int]int{},
		prompts: map[int][]int{}, starts: map[key]string{}, kind: map[key]string{}}
	return host.Module{
		Name:    "messaging",
		Prompt:  fmt.Sprintf(prompt, lv[0], lv[1], lv[2], lv[3]),
		Session: schemaSession,
		Types:   schemaTypes,
		Check: func(s *host.Session, reply string) string {
			_, problem := parse(reply, s.Prefix())
			return problem
		},
		Started: m.started,
		Events:  m.event,
		// done is the host's, answered here too, so that each done event
		// is known to be done's or blocked's.
		Commands:  map[string]func(host.Call) int{"chat": m.chat, "done": m.end("done"), "blocked": m.end("blocked")},
		TakesDone: true,
		Words:     []string{"start"},
	}
}

// started keeps a job's start message until the record has its program, so
// that the message knows its prompt, and sets the job's watchdog time.
func (m *state) started(s *host.Session, n int, kind, program string) {
	m.mu.Lock()
	m.sessions[s.Number()] = s
	m.mu.Unlock()
	st, problem := parse(program, s.Prefix())
	if kind != "job" || problem != "" || st.only {
		return
	}
	m.mu.Lock()
	m.starts[key{s.Number(), n}] = st.text
	m.mu.Unlock()
	s.SetWatchdog(m.levels[st.level-1])
}

// event records the start message once its program is recorded, and done's
// or blocked's text as the last message.
// It runs for every event, pieces of replies and output too, so it returns
// at once for those. done means STOP was asked for: the program may still run.
func (m *state) event(e host.Event) {
	if e.Kind != "replies" && e.Kind != "programs" && e.Kind != "done" {
		return
	}
	k := key{e.Session, e.Program}
	var kind, text string // a message to add
	m.mu.Lock()
	s := m.sessions[e.Session]
	switch e.Kind {
	case "replies":
		m.prompt[e.Session] = e.Prompt
	case "programs":
		p := m.prompts[e.Session]
		for len(p) < e.Program { // after a restart programs go on from the record's
			p = append(p, m.prompt[e.Session])
		}
		m.prompts[e.Session] = p
		if t, ok := m.starts[k]; ok {
			kind, text = "start", t
			delete(m.starts, k)
		}
	case "done":
		kind, text = "done", e.Text
		if b := m.kind[k]; b != "" {
			kind = b
		}
	}
	m.mu.Unlock()
	if text = strings.TrimRight(text, "\n"); s != nil && strings.TrimSpace(text) != "" {
		if err := m.add(s, k, kind, text, false); err != nil && s.Err() == nil {
			s.Note(fmt.Sprintf("messaging: the agent's %s message was not recorded: %v", kind, err))
		}
	}
}

// add appends one message, with the prompt its program answers: known after
// the program has ended too, as for a chat from a job left in the
// background.
func (m *state) add(s *host.Session, k key, kind, text string, watchdog bool) error {
	m.mu.Lock()
	p, prompt := m.prompts[k.session], 0
	if k.program <= len(p) {
		prompt = p[k.program-1]
	}
	m.mu.Unlock()
	return s.Append("messages", Message{"agent", kind, clean(text), k.program, prompt, watchdog})
}

// text is a command's TEXT. shell gives standard input's text for an
// argument that is -, as from a heredoc, so its last newline goes.
func text(c host.Call) string { return strings.TrimRight(strings.Join(c.Args, " "), "\n") }

func (m *state) chat(c host.Call) int {
	t := text(c)
	if strings.TrimSpace(t) == "" {
		fmt.Fprintf(c.Out, "usage: %s chat TEXT\n", c.Session.Prefix())
		return 2
	}
	if err := m.add(c.Session, key{c.Session.Number(), c.Program}, "chat", t, c.Watchdog); err != nil {
		fmt.Fprintln(c.Out, err)
		return 1
	}
	return 0
}

// end is done or blocked: the host's done, whose event then carries kind.
func (m *state) end(kind string) func(host.Call) int {
	return func(c host.Call) int {
		t, p := text(c), c.Session.Prefix()
		switch {
		case kind == "done":
		case strings.TrimSpace(t) == "":
			fmt.Fprintf(c.Out, "usage: %s blocked TEXT, the question for the user\n", p)
			return 2
		case c.Watchdog:
			fmt.Fprintf(c.Out, "not for watchdog programs; answer the user with %s chat TEXT\n", p)
			return 2
		}
		k := key{c.Session.Number(), c.Program}
		m.ending.Lock()
		defer m.ending.Unlock()
		m.mu.Lock()
		m.kind[k] = kind
		m.mu.Unlock()
		err := c.Session.Done(c.Program, t)
		m.mu.Lock()
		delete(m.kind, k)
		m.mu.Unlock()
		if err != nil {
			fmt.Fprintln(c.Out, err)
			return 1
		}
		return 0
	}
}
