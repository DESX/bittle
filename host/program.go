package host

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"time"
)

// program is one run of a reply: a job, a watchdog program, or the monitor's
// look at a job.
type program struct {
	n      int
	kind   string // job, watchdog or monitor
	began  int    // ms
	file   string
	job    Job // nil while it waits at the gate, or if it could not start
	killed bool
}

// start gives a program to the runner, and follows it to its end.
func (s *Session) start(kind, text string) *program {
	s.programs++
	p := &program{n: s.programs, kind: kind, began: s.h.now()}
	var env []string
	if kind != "job" && s.job != nil && s.job.job != nil {
		env = append(env, "BITTLE_OUTPUT="+s.job.file)
	}
	r, err := s.runnerOf()
	if err == nil {
		p.job, err = r.Run(p.n, text, env)
	}
	if p.job != nil {
		p.file = p.job.File()
	}
	s.h.append(s, "programs", map[string]any{"kind": kind, "text": text, "output": p.file})
	for _, m := range s.h.o.Modules {
		if m.Started != nil {
			m.Started(s, p.n, kind, text)
		}
	}
	if err != nil {
		s.later(func() { s.ended(p, Result{Why: "it could not start: " + err.Error()}) })
		return p
	}
	if kind != "monitor" {
		p.job.Output(func(part []byte) {
			s.h.publish(Event{Session: s.n, Kind: "output", Text: string(part)})
		})
	}
	go func() {
		<-p.job.Done()
		res := p.job.Result()
		s.h.post(func() { s.ended(p, res) })
	}()
	return p
}

// kill ends a program. Its end is reported within a bounded time, even if
// its run context hangs (ARCHITECTURE.md, 3.3).
func (s *Session) kill(p *program) {
	if p == nil || p.killed || p.job == nil {
		return
	}
	p.killed = true
	p.job.Kill()
	time.AfterFunc(10*time.Second, func() {
		s.h.post(func() {
			if s.job == p || s.dog == p {
				s.ended(p, Result{Why: "lost: it did not end after it was killed"})
			}
		})
	})
}

// ended reports a program's end to the kernel, once.
func (s *Session) ended(p *program, r Result) {
	if s.job != p && s.dog != p {
		return
	}
	how := fmt.Sprintf("exit code %d", r.Code)
	switch {
	case r.Why != "":
		how = r.Why
	case p.killed:
		how = "killed"
	}
	seconds := (s.h.now() - p.began) / 1000
	s.h.append(s, fmt.Sprintf("programs.%d.end", p.n-1), map[string]any{
		"how": how, "code": r.Code, "seconds": seconds, "bytes": r.Size, "head": r.Head, "tail": r.Tail})
	s.fresh = append(s.fresh, result(p.kind, p.n, how, seconds, p.file, r.Tail, r.Size))
	if p == s.job {
		s.job = nil
		s.deliver("OPERATIONAL_DONE", s.m.OperationalDone)
		return
	}
	s.dog = nil
	s.deliver("WATCHDOG_DONE", s.m.WatchdogDone)
}

// commands answers what programs call. The host's own words go through the
// loop; a module's words run here, so a long answer streams.
func (s *Session) commands(n int, args []string, stdin io.Reader, out io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(out, "usage: %s COMMAND ...\n", s.h.prefix)
		return 2
	}
	word, rest := args[0], args[1:]
	var watchdog, current bool
	s.h.call(func() {
		watchdog = s.dog != nil && s.dog.n == n
		current = watchdog || (s.job != nil && s.job.n == n)
	})
	for _, m := range s.h.o.Modules {
		if f := m.Commands[word]; f != nil {
			return f(Call{Session: s, Program: n, Watchdog: watchdog, Args: rest, Stdin: stdin, Out: out})
		}
	}
	answer, code := "", 0
	s.h.call(func() { answer, code = s.command(n, word, rest, watchdog, current) })
	if answer != "" {
		fmt.Fprintln(out, answer)
	}
	return code
}

// command is one of the host's words, on the loop.
func (s *Session) command(n int, word string, args []string, watchdog, current bool) (string, int) {
	text := strings.Join(args, " ")
	if word == "post" {
		if strings.TrimSpace(text) == "" {
			return "nothing to post", 2
		}
		s.message(fmt.Sprintf("program %d", n), text)
		return "", 0
	}
	if !current {
		return "the program that called this has ended", 1
	}
	switch word {
	case "done":
		if watchdog {
			return "not for watchdog programs; to let the job go on, call " + s.h.prefix + " ok", 2
		}
		s.deliver("STOP", func(now int) { s.m.Stop(false, now) })
		s.h.publish(Event{Session: s.n, Kind: "done", Text: text})
	case "ok", "kill":
		if !watchdog {
			return "only for watchdog programs; when you are finished, call " + s.h.prefix + " done", 2
		}
		s.same = 0 // the chain of watchdog turns is over
		if word == "ok" {
			s.deliver("STOP", func(now int) { s.m.Stop(true, now) })
		} else {
			s.deliver("KILL", func(now int) { s.m.Kill(true, now) })
		}
	case "watchdog":
		var seconds int
		if _, err := fmt.Sscan(text, &seconds); err != nil {
			return "give a whole number of seconds", 2
		}
		s.deliver("SET_WATCHDOG", func(now int) { s.m.SetWatchdog(seconds*1000, watchdog, now) })
	default:
		return "unknown command: " + word, 2
	}
	return "", 0
}

// indent moves text two columns in. In a prompt only the host writes in the
// first column, so nothing quoted can pass for a line of the user.
func indent(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(strings.ToValidUTF8(s, "?"))
	return "  " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n  ")
}

func result(kind string, n int, how string, seconds int, file, tail string, size int64) string {
	var b bytes.Buffer
	switch kind {
	case "monitor":
		b.WriteString("The end of the running program's output so far")
	case "watchdog":
		fmt.Fprintf(&b, "Watchdog program %d ended after %d s, %s. Its output", n, seconds, how)
	default:
		fmt.Fprintf(&b, "Program %d ended after %d s, %s. Its output", n, seconds, how)
	}
	if size == 0 && tail == "" {
		b.WriteString(" is empty.")
		return b.String()
	}
	if int64(len(tail)) < size && kind != "monitor" {
		fmt.Fprintf(&b, " is %d bytes, all of it in %s. The end", size, file)
	}
	b.WriteString(":\n" + indent(tail))
	return b.String()
}
