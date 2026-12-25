package host

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// program is one run of a reply: a job, a watchdog program, or the monitor's
// look at a job.
type program struct {
	n      int
	kind   string // job, watchdog or monitor
	began  int    // ms
	file   string
	job    Job // nil while it waits at the gate or starts, or if it could not start
	killed bool
	wait   *time.Timer // until the runner answers: Limits.Start

	mu      sync.Mutex // the runner's goroutine and Output share what follows
	size    int64      // bytes of output the host has seen
	fans    map[int]func([]byte)
	nextFan int
	unsent  []byte // output for the next "output" event, which is posted
	posted  bool
}

// unsentCap bounds the output a program's next "output" event holds while
// the loop is behind; what comes beyond it is in the file and in Output.
const unsentCap = 1 << 20

// start records a program and gives it to the runner, off the loop; started
// follows it from there.
func (s *Session) start(kind, text string) *program {
	if kind == "job" && s.next != nil { // a new Spec's runner, now that nothing runs
		old := s.place
		s.place, s.next = s.next, nil
		go old.close()
	}
	s.programs++
	p := &program{n: s.programs, kind: kind, began: s.h.now(), fans: map[int]func([]byte){}}
	s.h.append(Event{Session: s.n, Kind: "programs", Program: p.n}, map[string]any{"kind": kind, "text": text})
	s.h.after = append(s.h.after, func() {
		for _, m := range s.h.o.Modules {
			if m.Started != nil {
				m.Started(s, p.n, kind, text)
			}
		}
	})
	var env []string
	if kind != "job" && s.job != nil && s.job.file != "" {
		env = append(env, "BITTLE_OUTPUT="+s.job.file)
	}
	// A runner that never answers, such as an SSH dial that hangs, is
	// reported lost; started kills a job that comes later.
	p.wait = time.AfterFunc(s.lim.Start, func() {
		s.h.post(func() {
			if s.current(p) && p.job == nil {
				s.ended(p, Result{Why: fmt.Sprintf("lost: the runner did not answer within %v", s.lim.Start)})
			}
		})
	})
	pl := s.place
	s.h.starting.Add(1)
	go func() {
		defer s.h.starting.Done()
		var job Job
		r, err := pl.get()
		if err == nil {
			job, err = r.Run(p.n, text, env)
		}
		if !s.h.post(func() { s.started(p, job, err) }) && job != nil {
			job.Kill() // the host has closed
		}
	}()
	return p
}

// current is whether p is the session's job or watchdog program.
func (s *Session) current(p *program) bool { return p != nil && (s.job == p || s.dog == p) }

// started takes the runner's answer for p.
func (s *Session) started(p *program, job Job, err error) {
	p.wait.Stop()
	switch {
	case s.err != nil: // closed or broken: the record takes nothing more
		if job != nil {
			go job.Kill()
		}
		return
	case err != nil:
		s.ended(p, Result{Why: "it could not start: " + err.Error()})
		return
	case !s.current(p):
		go job.Kill() // ended meanwhile, and already reported
		return
	}
	p.job, p.file = job, job.File()
	s.h.append(Event{Session: s.n, Kind: fmt.Sprintf("programs.%d.output", p.n-1), Program: p.n}, p.file)
	if p.killed {
		go job.Kill()
	}
	p.mu.Lock()
	p.size = job.Size()
	p.mu.Unlock()
	job.Output(func(part []byte) {
		p.mu.Lock()
		p.size += int64(len(part))
		fans := make([]func([]byte), 0, len(p.fans))
		for _, fn := range p.fans {
			fans = append(fans, fn)
		}
		// The parts the loop has not taken yet go in one event: one task
		// per program waits in the queue, however fast the output comes.
		p.unsent = append(p.unsent, part[:min(len(part), unsentCap-len(p.unsent))]...)
		post := !p.posted
		p.posted = true
		p.mu.Unlock()
		for _, fn := range fans {
			fn(part)
		}
		if post {
			s.h.postQuick(func() {
				p.mu.Lock()
				text := string(p.unsent)
				p.unsent, p.posted = nil, false
				p.mu.Unlock()
				s.h.emit(Event{Session: s.n, Kind: "output", Text: text, Program: p.n})
			})
		}
	})
	s.mu.Lock()
	s.live[p.n] = p
	s.mu.Unlock()
	go func() {
		<-job.Done()
		res := job.Result()
		s.h.post(func() { s.ended(p, res) })
	}()
}

// kill ends a program. Its end is reported within the Kill limit, even if
// the runner never answers (ARCHITECTURE.md, 3.3, rule 1).
func (s *Session) kill(p *program) {
	if p == nil || p.killed {
		return
	}
	p.killed = true
	if j := p.job; j != nil {
		go j.Kill()
	} // else it starts: started kills it
	time.AfterFunc(s.lim.Kill, func() {
		s.h.post(func() {
			if s.current(p) {
				s.ended(p, Result{Why: fmt.Sprintf("lost: it did not end within %v of being killed", s.lim.Kill)})
			}
		})
	})
}

// ended reports a program's end to the kernel, once. A closed or broken
// session records no end: its kernel could not take the event, and the next
// Open reports the program as lost.
func (s *Session) ended(p *program, r Result) {
	if !s.current(p) || s.err != nil {
		return
	}
	s.mu.Lock()
	delete(s.live, p.n)
	s.mu.Unlock()
	how := fmt.Sprintf("exit code %d", r.Code)
	switch {
	case r.Why != "":
		how = r.Why
	case p.killed:
		how = "killed"
	}
	seconds := (s.h.now() - p.began) / 1000
	s.h.append(Event{Session: s.n, Kind: fmt.Sprintf("programs.%d.end", p.n-1), Program: p.n}, map[string]any{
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

// commands answers what programs call, off the loop. A module's words run
// here, so a long answer streams; the host's own are checked and done in one
// call to the loop.
func (s *Session) commands(n int, args []string, stdin io.Reader, out io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(out, "usage: %s COMMAND ...\n", s.h.prefix)
		return 2
	}
	word, rest := args[0], args[1:]
	for _, m := range s.h.o.Modules {
		if f := m.Commands[word]; f != nil {
			var watchdog bool
			if s.h.call(func() { watchdog = s.dog != nil && s.dog.n == n }) != nil {
				fmt.Fprintln(out, "the host has stopped")
				return 1
			}
			return f(Call{Session: s, Program: n, Watchdog: watchdog, Args: rest, Stdin: stdin, Out: out})
		}
	}
	answer, code := "the host has stopped", 1
	s.h.call(func() { answer, code = s.command(n, word, rest) })
	if answer != "" {
		fmt.Fprintln(out, answer)
	}
	return code
}

// command is one of the host's words, on the loop.
func (s *Session) command(n int, word string, args []string) (string, int) {
	watchdog := s.dog != nil && s.dog.n == n
	current := watchdog || (s.job != nil && s.job.n == n)
	text := strings.Join(args, " ")
	if word == "post" {
		if strings.TrimSpace(text) == "" {
			return "nothing to post", 2
		}
		if s.err != nil {
			return "the session has stopped", 1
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
		s.h.emit(Event{Session: s.n, Kind: "done", Text: text, Program: n})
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

// result is what the model is told of a program's end. A program lost with
// the host or its runner may have written more than the host saw: the model
// is pointed to its file, and shown its tail if the host could read it.
func result(kind string, n int, how string, seconds int, file, tail string, size int64) string {
	var b bytes.Buffer
	switch kind {
	case "monitor":
		b.WriteString("The end of the running program's output so far")
	case "watchdog":
		fmt.Fprintf(&b, "Watchdog program %d ended after %d s, %s.", n, seconds, how)
	default:
		fmt.Fprintf(&b, "Program %d ended after %d s, %s.", n, seconds, how)
	}
	if kind != "monitor" && strings.HasPrefix(how, "lost") && file != "" {
		fmt.Fprintf(&b, " What it wrote before that is in %s.", file)
		switch {
		case tail == "":
			return b.String()
		case int64(len(tail)) < size:
			fmt.Fprintf(&b, " It is %d bytes. The end", size)
		default:
			b.WriteString(" It is")
		}
		b.WriteString(":\n" + indent(tail))
		return b.String()
	}
	if kind != "monitor" {
		b.WriteString(" Its output")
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
