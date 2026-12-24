//go:build unix

package kernel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// run is one program: a fresh bash in its own process group.
type run struct {
	n      int
	kind   string // job, watchdog or monitor
	output string
	began  int
	cmd    *exec.Cmd
	killed bool
	why    string        // why the harness killed it, if it did
	ended  chan struct{} // closed when bash has exited
}

func (s *session) start(kind, program string) *run {
	s.programs++
	path := filepath.Join(s.h.outputs, fmt.Sprintf("%d-%04d", s.n, s.programs))
	r := &run{n: s.programs, kind: kind, output: path + ".out", began: s.h.now(), ended: make(chan struct{})}
	r.cmd = exec.Command("bash", path+".sh")
	r.cmd.Dir = s.h.work
	r.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	r.cmd.Env = append(s.h.env, fmt.Sprintf("BITTLE_RUN=%d.%d", s.n, r.n))
	if s.job != nil {
		r.cmd.Env = append(r.cmd.Env, "BITTLE_OUTPUT="+s.job.output, fmt.Sprintf("BITTLE_PID=%d", s.job.group()))
	}
	script := program
	if s.h.unfence {
		script = unfence(program)
	}
	err := os.WriteFile(path+".sh", []byte(script+"\n"), 0o600)
	if err == nil {
		var out *os.File
		if out, err = os.OpenFile(r.output, os.O_CREATE|os.O_TRUNC|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			r.cmd.Stdout, r.cmd.Stderr = out, out
			err = r.cmd.Start()
			out.Close()
		}
	}
	s.h.append(s, "programs", map[string]any{"kind": kind, "text": program, "output": r.output, "group": r.group()})
	go s.follow(r, err)
	return r
}

func (r *run) group() int {
	if r.cmd.Process == nil {
		return 0
	}
	return r.cmd.Process.Pid
}

// follow shows the output as it grows and reports the end, once.
func (s *session) follow(r *run, err error) {
	how := ""
	if err != nil {
		how = "it could not start: " + err.Error()
		close(r.ended)
	} else {
		go func() { r.cmd.Wait(); close(r.ended) }()
	}
	f, _ := os.Open(r.output)
	show := func(rest bool) {
		for buf := make([]byte, 32<<10); f != nil && r.kind != "monitor"; {
			// A program that prints faster than a terminal shows it: skip ahead.
			at, _ := f.Seek(0, io.SeekCurrent)
			if end, err := f.Seek(0, io.SeekEnd); err == nil && end-at > 256<<10 {
				at = end - 16<<10
				s.h.do <- func() { s.h.say(s, "[output skipped; all of it is in %s]", r.output) }
			}
			f.Seek(at, io.SeekStart)
			n, _ := f.Read(buf)
			if n == 0 {
				return
			}
			part := string(buf[:n])
			s.h.do <- func() { s.h.stream(s, part, false) }
			if !rest {
				return
			}
		}
	}
	capped := false
	for tick := time.NewTicker(50 * time.Millisecond); ; {
		select {
		case <-tick.C:
			show(false)
			if why := s.h.tooBig(r.output); why != "" && !capped {
				capped = true
				s.h.do <- func() {
					if !r.killed {
						r.why = why
						s.h.say(s, "[program %d killed: %s]", r.n, why)
						r.kill()
					}
				}
			}
			continue
		case <-r.ended:
		}
		tick.Stop()
		break
	}
	show(true)
	if f != nil {
		f.Close()
	}
	s.h.do <- func() {
		if how == "" {
			how = r.cmd.ProcessState.String()
			if r.killed {
				how = "killed"
			}
			if r.why != "" {
				how = "killed by the harness: " + r.why
			}
		}
		s.ended(r, how)
	}
}

// kill asks the whole group to end, and makes it end a second later.
func (r *run) kill() {
	if r == nil || r.killed || r.group() == 0 {
		return
	}
	r.killed = true
	syscall.Kill(-r.group(), syscall.SIGTERM)
	go func() {
		select {
		case <-r.ended:
		case <-time.After(time.Second):
		}
		syscall.Kill(-r.group(), syscall.SIGKILL)
	}()
}

// tooBig says why a program must end because of its output, if it must.
func (h *harness) tooBig(path string) string {
	if info, err := os.Stat(path); err == nil && info.Size() > int64(h.maxOut) {
		return fmt.Sprintf("its output passed %v, the most a program may write", h.maxOut)
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(filepath.Dir(path), &fs) == nil && int64(fs.Bavail)*int64(fs.Bsize) < int64(h.minFree) {
		return fmt.Sprintf("less than %v is free on the disk", h.minFree)
	}
	return ""
}

// size is a number of bytes, written with K, M, G or T.
type size int64

func (n size) String() string {
	for _, u := range []string{"T", "G", "M", "K"} {
		if m := size(1) << (10 * (strings.Index("KMGT", u) + 1)); n >= m && n%m == 0 {
			return fmt.Sprintf("%d %sB", n/m, u)
		}
	}
	return fmt.Sprintf("%d bytes", int64(n))
}

func (n *size) Set(s string) error {
	s = strings.ToUpper(strings.TrimSuffix(strings.TrimSpace(s), "B"))
	shift := 0
	if i := strings.Index("KMGT", s[max(len(s)-1, 0):]); s != "" && i >= 0 {
		shift, s = 10*(i+1), s[:len(s)-1]
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 || v > (1<<62)>>shift {
		return fmt.Errorf("give a size such as 500M or 100G")
	}
	*n = size(v << shift)
	return nil
}

// tail returns the last n bytes of a file, and its size.
func tail(path string, n int) (string, int64) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0
	}
	defer f.Close()
	size, _ := f.Seek(0, io.SeekEnd)
	f.Seek(max(size-int64(n), 0), io.SeekStart)
	b, _ := io.ReadAll(io.LimitReader(f, int64(n)))
	return string(bytes.ToValidUTF8(b, nil)), size
}

// unfence takes off a code fence around a whole reply.
func unfence(s string) string {
	t := strings.TrimSpace(s)
	first, rest, ok := strings.Cut(t, "\n")
	if ok && strings.HasPrefix(first, "```") && strings.HasSuffix(rest, "```") {
		return strings.TrimSuffix(rest, "```")
	}
	return s
}

// The commands programs call. They are this same binary under other names, and
// talk to the harness over a socket.

var commandNames = []string{"bittle-watchdog", "bittle-done", "bittle-ok", "bittle-kill", "bittle-post"}

type request struct {
	Run, Command, Text string
}

// command is main for those names.
func command(name string, args []string) int {
	req := request{Run: os.Getenv("BITTLE_RUN"), Command: name, Text: strings.Join(args, " ")}
	if name == "bittle-post" && len(args) == 0 {
		b, _ := io.ReadAll(os.Stdin)
		req.Text = string(b)
	}
	answer := "no harness is running"
	if c, err := net.Dial("unix", os.Getenv("BITTLE_SOCKET")); err == nil {
		json.NewEncoder(c).Encode(req)
		b, _ := io.ReadAll(c)
		answer = string(b)
	}
	if answer != "ok" {
		fmt.Fprintf(os.Stderr, "%s: %s\n", name, answer)
		return 1
	}
	return 0
}

func (h *harness) serve(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			var req request
			if json.NewDecoder(c).Decode(&req) != nil {
				return
			}
			answer := make(chan string, 1)
			h.do <- func() { answer <- h.command(req) }
			io.WriteString(c, <-answer)
		}()
	}
}

func (h *harness) command(req request) string {
	var sn, n int
	fmt.Sscanf(req.Run, "%d.%d", &sn, &n)
	if sn < 1 || sn > len(h.sessions) {
		return "not started by this harness"
	}
	s := h.sessions[sn-1]
	if req.Command == "bittle-post" {
		if strings.TrimSpace(req.Text) == "" {
			return "nothing to post"
		}
		s.message(fmt.Sprintf("callback from program %d", n), req.Text)
		return "ok"
	}
	watchdog := s.dog != nil && s.dog.n == n
	if !watchdog && (s.job == nil || s.job.n != n) {
		return "the program that called this has ended"
	}
	e := Event{from_watchdog: watchdog}
	switch req.Command {
	case "bittle-done":
		if e.kind = STOP; watchdog {
			return "not for watchdog turns; to let the long program go on, call bittle-ok"
		}
	case "bittle-ok":
		if e.kind = STOP; !watchdog {
			return "only for watchdog turns; when you are finished, call bittle-done"
		}
	case "bittle-kill":
		if e.kind = KILL; !watchdog {
			return "only for watchdog turns; a program ends itself with exit"
		}
	case "bittle-watchdog":
		seconds, err := strconv.Atoi(strings.TrimSpace(req.Text))
		if err != nil {
			return "give a whole number of seconds"
		}
		e.kind, e.seconds = SET_WATCHDOG, seconds
	default:
		return "unknown command"
	}
	if watchdog && (e.kind == STOP || e.kind == KILL) {
		s.same = 0 // the chain of watchdog turns is over
	}
	s.deliver(e)
	return "ok"
}
