//go:build unix

package kernel

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	trak "github.com/desx/trak/go"
)

const help = `A line is a message to the session shown. Commands:
  /new [name]      start a session and show it
  /sessions        list them
  /switch WHICH    show another one, by name or number
  /abort           stop what this session does (also Ctrl-C; twice leaves)
  /log             where the files are
  /help            this
  /quit            leave; what still runs is stopped, and taken up at the next start`

func (h *harness) openTerminal() {
	info, err := os.Stdout.Stat()
	h.terminal = err == nil && info.Mode()&os.ModeCharDevice != 0
	if len(h.sessions) == 0 {
		h.current = h.newSession("main")
		h.say(nil, "/help lists the commands.")
	} else {
		// The one that was shown last.
		h.current = h.sessions[0]
		latest := uint64(0)
		for _, s := range h.sessions {
			if at := s.looked(); at > latest {
				h.current, latest = s, at
			}
		}
		h.recap(h.current)
	}
	h.leave(h.current) // the next start shows it again, however this one ends
	go h.readLines()
}

// session makes the host side of a session; newSession also records it.
func (h *harness) session(name string) *session {
	s := &session{h: h, n: len(h.sessions) + 1, name: name, model: h.model()}
	s.kernel.host, s.kernel.config = s, h.config
	s.seen = Session{config: h.config}
	h.sessions = append(h.sessions, s)
	return s
}

func (h *harness) newSession(name string) *session {
	if _, err := h.file.Append("sessions", map[string]any{"name": h.scrub(name)}); err != nil {
		fmt.Fprintln(os.Stderr, "can't record the session:", err)
		h.quit, h.code = true, 1
	}
	return h.session(name)
}

func (h *harness) find(which string) *session {
	for _, s := range h.sessions {
		if s.name == which {
			return s
		}
	}
	if n, err := strconv.Atoi(which); err == nil && n >= 1 && n <= len(h.sessions) {
		return h.sessions[n-1]
	}
	return nil
}

// line takes one line the user typed.
func (h *harness) line(line string) {
	h.aborted = false // Ctrl-C starts over
	h.inLine = false  // the terminal went to a new line with the user
	if line == "" {
		return
	}
	if !strings.HasPrefix(line, "/") {
		h.current.message("user", line)
		return
	}
	command, rest, _ := strings.Cut(line, " ")
	rest = strings.TrimSpace(rest)
	switch command {
	case "/new":
		if rest == "" {
			rest = fmt.Sprintf("s%d", len(h.sessions)+1)
		}
		if h.find(rest) != nil {
			h.say(nil, "There is a session %s already.", rest)
			break
		}
		h.leave(h.current)
		h.current = h.newSession(rest)
		h.leave(h.current)
	case "/sessions":
		for _, s := range h.sessions {
			mark := " "
			if s == h.current {
				mark = "*"
			}
			h.say(nil, "%s %d  %-16s %s", mark, s.n, s.name, s.state())
		}
	case "/switch":
		s := h.find(rest)
		if s == nil {
			h.say(nil, "No session %q; /sessions lists them.", rest)
		} else if s != h.current {
			h.leave(h.current)
			h.current = s
			h.recap(s)
			h.leave(s)
		}
	case "/abort":
		h.current.abort()
	case "/log":
		h.say(nil, "record: %s", h.record)
		h.say(nil, "output: %s", filepath.Join(h.outputs, fmt.Sprintf("%d-*.out", h.current.n)))
	case "/help":
		h.say(nil, "%s", help)
	case "/quit":
		h.quit = true
		return
	default:
		h.say(nil, "No command %s; /help lists them.", command)
	}
	h.prompt()
}

// Output. Only the session shown prints; a nil session is the harness itself.

func (h *harness) prompt() {
	if h.terminal && !h.quit && h.current.state() == "idle" {
		h.fresh()
		fmt.Printf("%s> ", h.current.name)
		h.inLine = true
	}
}

func (h *harness) fresh() {
	h.color(false)
	if h.inLine {
		fmt.Println()
	}
	h.inLine = false
}

func (h *harness) color(dim bool) {
	if h.terminal && h.dim != dim {
		fmt.Print(map[bool]string{true: "\x1b[2m", false: "\x1b[0m"}[dim])
	}
	h.dim = dim
}

func (h *harness) say(s *session, format string, args ...any) {
	if s != nil && s != h.current {
		return
	}
	h.fresh()
	fmt.Println(h.scrub(fmt.Sprintf(format, args...)))
}

// stream prints a piece of a reply or of a program's output.
func (h *harness) stream(s *session, part string, reply bool) {
	if s != h.current || part == "" {
		return
	}
	if h.dim != reply {
		h.fresh()
	}
	h.color(reply)
	fmt.Print(h.scrub(part))
	h.inLine = !strings.HasSuffix(part, "\n")
}

// notice is one line about a session that is not shown.
func (h *harness) notice(s *session, text string) {
	if s != h.current {
		h.say(nil, "[%d %s %s]", s.n, s.name, text)
		h.prompt()
	}
}

func (h *harness) wentIdle(s *session) {
	if s == h.current {
		h.prompt()
	} else if strings.HasSuffix(s.last, "?") {
		h.notice(s, "asks: "+s.last)
	} else {
		h.notice(s, "is idle: "+s.last)
	}
	h.endOfInput()
}

// endOfInput leaves when nobody can type any more and nothing runs.
func (h *harness) endOfInput() {
	if !h.eof {
		return
	}
	for _, s := range h.sessions {
		if s.state() != "idle" {
			return
		}
	}
	h.quit = true
}

// The recap: what the record says happened since the user last looked.

func (h *harness) leave(s *session) { h.append(s, "looked", int(h.file.Version())) }

func (s *session) looked() uint64 {
	it, err := last(s.h.file.Latest(), s.path()+".looked")
	if err != nil {
		return 0
	}
	return uint64(it.num(""))
}

func (h *harness) recap(s *session) {
	v := h.file.Latest()
	var lines []string
	replies, output := 0, ""
	from := s.looked()
	err := h.file.Changes(from, v.Version(), s.path(), func(a trak.Append) error {
		part := strings.Split(a.Path, ".") // sessions.N.list.M…
		if len(part) < 4 {
			return nil
		}
		switch {
		case part[2] == "replies":
			replies++
		case part[2] == "inbox":
			o, err := v.Object(a.Path)
			if err != nil {
				return err
			}
			values, err := o.Values()
			lines = append(lines, values["source"]+": "+short(values["text"]))
			return err
		case part[2] == "programs" && len(part) == 6: // its end
			p := strings.Join(part[:4], ".")
			kind, err := v.Text(p + ".kind")
			if err != nil || kind == "monitor" {
				return err
			}
			o, err := v.Object(a.Path)
			if err != nil {
				return err
			}
			values, err := o.Values()
			n, _ := strconv.Atoi(part[3])
			lines = append(lines, fmt.Sprintf("%s %d: %s after %s s", kind, n+1, values["how"], values["seconds"]))
			output, _ = v.Text(p + ".output")
			return err
		}
		return nil
	})
	if err != nil {
		h.say(nil, "[no recap: %v]", err)
		return
	}
	if s.job != nil {
		lines = append(lines, fmt.Sprintf("job %d: runs since %d s", s.job.n, h.now()-s.job.began))
		output = s.job.output
	}
	h.say(nil, "-- %d %s, %s. Replies since you last looked: %d", s.n, s.name, s.state(), replies)
	const most = 6
	if len(lines) > most {
		h.say(nil, "   … %d earlier", len(lines)-most)
		lines = lines[len(lines)-most:]
	}
	for _, l := range lines {
		h.say(nil, "   %s", l)
	}
	if text, _ := tail(output, 600); strings.TrimSpace(text) != "" {
		all := strings.Split(strings.TrimSpace(text), "\n")
		h.say(nil, "%s", strings.Join(all[max(len(all)-5, 0):], "\n"))
	}
	h.say(nil, "--")
}

func short(s string) string {
	s, _, more := strings.Cut(strings.TrimSpace(s), "\n")
	if r := []rune(s); len(r) > 70 {
		s, more = string(r[:70]), true
	}
	if more {
		s += "…"
	}
	return s
}
