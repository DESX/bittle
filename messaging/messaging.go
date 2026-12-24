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
  {P} done TEXT     you are finished: TEXT is your last message, the result.
  {P} blocked TEXT  you can't go on without the user: TEXT is your question. The task ends with it, as with done.
A reply that is only {P} done TEXT or {P} blocked TEXT needs no start call. To "how many files are here?" a whole reply would be:

{P} start 1 "Counting the files"
{P} done "There are $(ls | wc -l) files here."

A watchdog reply needs no start call. If the user wrote while a program runs, answer in the watchdog program with {P} chat, and let the program go on unless the message asks you to stop it. For example: {P} chat "The build is half done."; {P} ok`

type key struct{ session, program int }

type state struct {
	levels   [4]int
	mu       sync.Mutex
	sessions map[int]*host.Session
	prompt   map[int]int      // a session's last reply: the prompt it answers
	programs map[key]int      // a running program: the prompt it answers
	starts   map[key]string   // a job's start message, until its program is recorded
	blocked  map[key][]string // blocked's texts whose done events have not come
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
		programs: map[key]int{}, starts: map[key]string{}, blocked: map[key][]string{}}
	return host.Module{
		Name:    "messaging",
		Prompt:  fmt.Sprintf(prompt, lv[0], lv[1], lv[2], lv[3]),
		Session: schemaSession,
		Types:   schemaTypes,
		Check: func(s *host.Session, reply string) string {
			_, problem := parse(reply, s.Prefix())
			return problem
		},
		Started:  m.started,
		Events:   m.event,
		Commands: map[string]func(host.Call) int{"chat": m.chat, "blocked": m.block},
		Words:    []string{"start"},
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
	end := strings.HasPrefix(e.Kind, "programs.") && strings.HasSuffix(e.Kind, ".end")
	if e.Kind != "replies" && e.Kind != "programs" && e.Kind != "done" && !end {
		return
	}
	k := key{e.Session, e.Program}
	var kind, text string // a message to add
	m.mu.Lock()
	s := m.sessions[e.Session]
	switch {
	case e.Kind == "replies":
		m.prompt[e.Session] = e.Prompt
	case e.Kind == "programs":
		m.programs[k] = m.prompt[e.Session]
		if t, ok := m.starts[k]; ok {
			kind, text = "start", t
			delete(m.starts, k)
		}
	case e.Kind == "done":
		// A done event of blocked's has its text; one of the host's done may
		// come first, as in "done x; blocked y", so the text says which.
		kind, text = "done", e.Text
		if b := m.blocked[k]; len(b) > 0 && b[0] == e.Text {
			kind, m.blocked[k] = "blocked", b[1:]
		}
	case end:
		delete(m.programs, k)
		delete(m.blocked, k)
	}
	m.mu.Unlock()
	if text = strings.TrimRight(text, "\n"); strings.TrimSpace(text) != "" {
		m.add(s, k, kind, text, false)
	}
}

// add appends one message. In a hook an error has nowhere to go: a record
// that can't be written breaks the session anyway.
func (m *state) add(s *host.Session, k key, kind, text string, watchdog bool) error {
	if s == nil {
		return fmt.Errorf("unknown session %d", k.session)
	}
	m.mu.Lock()
	p := m.programs[k]
	m.mu.Unlock()
	return s.Append("messages", Message{"agent", kind, clean(text), k.program, p, watchdog})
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
	m.mu.Lock()
	m.sessions[c.Session.Number()] = c.Session
	m.mu.Unlock()
	if err := m.add(c.Session, key{c.Session.Number(), c.Program}, "chat", t, c.Watchdog); err != nil {
		fmt.Fprintln(c.Out, err)
		return 1
	}
	return 0
}

func (m *state) block(c host.Call) int {
	t, p := text(c), c.Session.Prefix()
	switch {
	case strings.TrimSpace(t) == "":
		fmt.Fprintf(c.Out, "usage: %s blocked TEXT, the question for the user\n", p)
		return 2
	case c.Watchdog:
		fmt.Fprintf(c.Out, "not for watchdog programs; answer the user with %s chat TEXT\n", p)
		return 2
	}
	k := key{c.Session.Number(), c.Program}
	m.mu.Lock()
	m.blocked[k] = append(m.blocked[k], t)
	m.mu.Unlock()
	if err := c.Session.Done(c.Program, t); err != nil {
		m.mu.Lock()
		if b := m.blocked[k]; len(b) > 0 {
			m.blocked[k] = b[:len(b)-1]
		}
		m.mu.Unlock()
		fmt.Fprintln(c.Out, err)
		return 1
	}
	return 0
}
