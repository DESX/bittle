// Package term is the minimal terminal harness: an application built from
// host, shell and backend, mainly for trying real models. It reads lines,
// sends them to the current session as the user's messages, prints what the
// session does as it happens, and switches between sessions.
// docs/ARCHITECTURE.md, section 4, is its contract.
package term

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/shell"
)

// Options say what Run reads, prints and drives.
type Options struct {
	In  io.Reader // lines; Run does not close it
	Out io.Writer

	// Host is a host to drive, which the caller opened and closes. Without
	// it, Run opens one on File, asking Model, with programs on this machine,
	// and closes it at the end.
	Host      *host.Host
	File      string     // the trak file
	Model     host.Model // the model of every session
	Dir       string     // where programs start; "": the current directory
	Messaging bool       // the start call, and the agent's messages printed
	Limits    host.Limits
}

// Help lists the commands.
const Help = `A line goes to the current session as your message. Commands:
  :new NAME   start a session and switch to it
  :ls         list the sessions; * is the current one
  :go N       switch to session N
  :stop       stop what the current session runs
  :quit       leave; so does the end of the input, once every session is idle
  ::TEXT      send ":TEXT"
`

type term struct {
	o    Options
	h    *host.Host
	wake chan struct{} // an event came

	mu     sync.Mutex
	cur    *host.Session
	block  string         // the stream being printed, such as "program 3"
	mid    bool           // the last write did not end its line
	sent   map[int]int    // messages sent that the host has not recorded yet
	seen   map[int]string // each session's last state event, once printed
	cancel func()
}

// Run reads lines from o.In until :quit, the end of the input or ctx's end.
// Programs that still run then are ended with the host, if Run opened it.
func Run(ctx context.Context, o Options) error {
	t := &term{o: o, h: o.Host, wake: make(chan struct{}, 1), sent: map[int]int{}, seen: map[int]string{}}
	if t.h == nil {
		if o.Model == nil || o.File == "" {
			return errors.New("term: Options needs a Host, or a File and a Model")
		}
		if err := t.open(); err != nil {
			return err
		}
		defer t.h.Close()
	}
	t.mu.Lock()
	t.cancel = t.h.Subscribe(t.event)
	t.mu.Unlock()
	defer func() { t.mu.Lock(); t.cancel(); t.mu.Unlock() }()
	ss := t.h.Sessions()
	if len(ss) == 0 {
		s, err := t.h.Start("main")
		if err != nil {
			return err
		}
		ss = append(ss, s)
	}
	t.print(":help lists the commands")
	t.switchTo(ss[len(ss)-1])

	lines, stop := make(chan string), make(chan struct{})
	defer close(stop)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(o.In)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-stop:
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case line, ok := <-lines:
			if !ok {
				return t.drain(ctx)
			}
			if t.command(line) {
				return nil
			}
		}
	}
}

func (t *term) open() error {
	dir, err := filepath.Abs(t.o.Dir)
	if err != nil {
		return err
	}
	var mods []host.Module
	if t.o.Messaging {
		mods = append(mods, messaging.Module())
	}
	name := strings.TrimSuffix(filepath.Base(t.o.File), filepath.Ext(t.o.File))
	spec := func(s *host.Session) (host.Spec, error) {
		folder := fmt.Sprintf(".bittle/%s-%d", name, s.Number()) // the output and the runner's own files
		return host.Spec{Model: t.o.Model, Limits: t.o.Limits, Runner: shell.Runner(shell.Options{Workdir: dir, Folder: folder})}, nil
	}
	t.h, err = host.Open(host.Options{File: t.o.File, Modules: mods, Spec: spec})
	return err
}

// drain waits, after the end of the input, until every session is idle.
func (t *term) drain(ctx context.Context) error {
	for {
		t.mu.Lock()
		busy := false
		for _, s := range t.h.Sessions() {
			st := s.State()
			// The host's state can be idle before its event is printed; wait for that too.
			seen, ok := t.seen[s.Number()]
			busy = busy || st != "broken" && (st != "idle" || t.sent[s.Number()] > 0 || ok && seen != "idle")
		}
		t.mu.Unlock()
		if !busy {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.wake:
		}
	}
}

// command runs one line, and says whether it was :quit.
func (t *term) command(line string) (quit bool) {
	if !strings.HasPrefix(line, ":") || strings.HasPrefix(line, "::") {
		if line = strings.TrimPrefix(line, ":"); strings.TrimSpace(line) != "" {
			t.mu.Lock()
			t.sent[t.cur.Number()]++
			t.mu.Unlock()
			t.cur.Send("user", line)
		}
		return false
	}
	word, arg, _ := strings.Cut(line[1:], " ")
	arg = strings.TrimSpace(arg)
	switch word {
	case "new":
		if arg == "" {
			t.print("usage: :new NAME")
		} else if s, err := t.h.Start(arg); err != nil {
			t.print("can't start it: " + err.Error())
		} else {
			t.switchTo(s)
		}
	case "ls":
		for _, s := range t.h.Sessions() {
			mark := " "
			if s == t.current() {
				mark = "*"
			}
			t.print(mark + " " + t.title(s))
		}
	case "go":
		n, _ := strconv.Atoi(arg)
		if s := t.h.Session(n); s == nil {
			t.print("no session " + strconv.Quote(arg) + "; :ls lists them")
		} else {
			t.switchTo(s)
		}
	case "stop":
		t.current().Stop()
	case "quit":
		return true
	case "help":
		t.print(strings.TrimSuffix(Help, "\n"))
	default:
		t.print("no command :" + word + "; :help lists them")
	}
	return false
}

func (t *term) current() *host.Session { t.mu.Lock(); defer t.mu.Unlock(); return t.cur }

func (t *term) switchTo(s *host.Session) {
	t.mu.Lock()
	t.cur = s
	t.mu.Unlock()
	t.print("-- session " + t.title(s))
}

// title is a session's number, name and state, with why if it is broken.
func (t *term) title(s *host.Session) string {
	name, _ := t.h.File().Latest().Text(s.Path() + ".name")
	return fmt.Sprintf("%d %s, %s", s.Number(), name, state(s))
}

func state(s *host.Session) string {
	if err := s.Err(); err != nil {
		return "broken: " + err.Error()
	}
	return s.State()
}

// event prints what the current session does, and of the others only when
// one stops.
func (t *term) event(e host.Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	select { // drain looks again
	case t.wake <- struct{}{}:
	default:
	}
	switch e.Kind {
	case "lost": // cut off for falling behind: follow again, and stop waiting for what was missed
		t.line("[some events were missed]")
		t.cancel = t.h.Subscribe(t.event)
		clear(t.sent)
		clear(t.seen)
		return
	case "inbox":
		t.sent[e.Session] = max(t.sent[e.Session]-1, 0)
	case "state":
		text := e.Text
		defer func() { t.seen[e.Session] = text }() // after it is printed
	}
	at := t.h.File().Latest()
	if t.cur == nil || e.Session != t.cur.Number() {
		if e.Kind == "state" && (e.Text == "idle" || e.Text == "broken") {
			t.line(fmt.Sprintf("[session %d is %s]", e.Session, e.Text))
		}
		return
	}
	switch e.Kind {
	case "part":
		t.stream("reply", e.Text)
	case "output":
		t.stream(fmt.Sprintf("program %d", e.Program), e.Text)
	case "note":
		t.line("[note] " + e.Text)
	case "notes":
		text, _ := at.Text(e.Path)
		t.line("[to the model] " + text)
	case "done":
		t.line("[done] " + e.Text)
	case "messages":
		var m messaging.Message
		if o, err := at.Object(e.Path); err == nil && o.Decode(&m) == nil && m.Kind != "done" && m.Kind != "blocked" {
			t.line("agent: " + m.Text) // done and blocked come as the done event
		}
	case "state":
		if e.Text == "broken" {
			e.Text = state(t.cur)
		}
		t.line("[" + e.Text + "]")
	default:
		if how, err := at.Text(e.Path + ".how"); err == nil && strings.HasSuffix(e.Kind, ".end") {
			t.line(fmt.Sprintf("[program %d ended: %s]", e.Program, how)) // such as "exit code 0" or "killed"
		}
	}
}

// stream prints a piece of a reply or of output, under a heading when the
// stream changes. t.mu is held.
func (t *term) stream(block, text string) {
	if t.block != block {
		t.line("[" + block + "]")
		t.block = block
	}
	io.WriteString(t.o.Out, text)
	t.mid = text != "" && !strings.HasSuffix(text, "\n") || t.mid && text == ""
}

// line prints a line of its own. t.mu is held.
func (t *term) line(s string) {
	if t.mid {
		io.WriteString(t.o.Out, "\n")
	}
	io.WriteString(t.o.Out, s+"\n")
	t.mid, t.block = false, ""
}

func (t *term) print(s string) { t.mu.Lock(); t.line(s); t.mu.Unlock() }
