package shell

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed runner.sh
var runner string

// ErrLost is returned when the connection to the run context is gone.
var ErrLost = errors.New("the connection to the run context was lost")

// Options describe a connection.
type Options struct {
	Hops     []Hop
	Programs Programs
	Workdir  string // where scripts start; "" is the home directory
	Folder   string // the session's folder below it, with forward slashes
	Prefix   string // the name of the command in scripts
	Env      []string
	// Request answers a command that script run gave.
	Request func(run int, args []string) (out string, code int)
}

// Conn is a runner at the far end of a run context.
type Conn struct {
	Workdir string // as the far end sees it
	Dir     string // the session's folder there

	opt   Options
	cmd   *exec.Cmd
	stdin io.WriteCloser
	wmu   sync.Mutex // one command line at a time

	mu      sync.Mutex
	nextID  int
	answers map[int]chan answer
	jobs    map[int]*Job
	stderr  []string // the last lines, for an error message
	err     error
	lost    chan struct{} // closed when the connection ends
}

type answer struct {
	code int
	text string
}

// Dial starts the runner and waits until it is ready.
func Dial(ctx context.Context, o Options) (*Conn, error) {
	argv := command(o.Hops, o.Programs)
	c := &Conn{opt: o, answers: map[int]chan answer{}, jobs: map[int]*Job{}, lost: make(chan struct{})}
	c.cmd = exec.Command(argv[0], argv[1:]...)
	c.cmd.Env = append(os.Environ(), o.Env...)
	var err error
	if c.stdin, err = c.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	stdout, err := c.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := c.cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := c.cmd.Start(); err != nil {
		return nil, fmt.Errorf("can't start the run context: %w", err)
	}
	ready := make(chan error, 1)
	errDone := make(chan struct{})
	go c.readErr(stderr, errDone)
	go c.read(stdout, ready, errDone)
	go func() {
		// The writes block until the far end reads, so they can't hold up Dial.
		// The runner's text has no zero byte; one ends it.
		c.write(runner + "\x00")
		c.write(fmt.Sprintf("I %s %s %s\n", escape(o.Workdir), escape(o.Folder), escape(o.Prefix)))
	}()
	select {
	case err = <-ready:
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil {
		c.Close()
		c.cmd.Process.Kill() // it may wait for an answer nobody will give
		return nil, err
	}
	return c, nil
}

func (c *Conn) write(s string) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err := io.WriteString(c.stdin, s)
	return err
}

// readErr collects messages, and passes the runner's own notices back as
// commands (see runner.sh).
func (c *Conn) readErr(r io.Reader, done chan struct{}) {
	defer close(done)
	b := bufio.NewReader(r)
	for {
		line, err := b.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if rest, ok := strings.CutPrefix(line, "BITTLE-"); ok {
			c.write(rest + "\n")
		} else if line != "" {
			c.mu.Lock()
			if c.stderr = append(c.stderr, line); len(c.stderr) > 20 {
				c.stderr = c.stderr[1:]
			}
			c.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// read handles frames until the connection ends.
func (c *Conn) read(r io.Reader, ready chan<- error, errDone <-chan struct{}) {
	b := bufio.NewReaderSize(r, 64<<10)
	started := false
	var err error
	for {
		var line string
		if line, err = b.ReadString('\n'); err != nil {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if !started {
			// A login shell may print a greeting first.
			if v, ok := strings.CutPrefix(line, "BITTLE-H "); ok {
				c.Workdir, c.Dir, _ = strings.Cut(decode(v), "\n")
				started = true
				ready <- nil
			} else if v, ok := strings.CutPrefix(line, "BITTLE-F "); ok {
				ready <- errors.New(decode(v))
				started = true
			}
			continue
		}
		if err = c.frame(line, b); err != nil {
			break
		}
	}
	select { // the last words usually say why
	case <-errDone:
	case <-time.After(200 * time.Millisecond):
	}
	c.mu.Lock()
	why := ErrLost
	if len(c.stderr) > 0 {
		why = fmt.Errorf("%w: %s", ErrLost, strings.Join(c.stderr, "; "))
	}
	c.err = why
	jobs := c.jobs
	c.jobs = map[int]*Job{}
	close(c.lost)
	c.mu.Unlock()
	for _, j := range jobs {
		j.finish(Result{Lost: true, Code: -1})
	}
	if !started {
		ready <- why
	}
	c.stdin.Close()
	c.cmd.Wait()
}

func decode(s string) string {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return ""
	}
	return string(b)
}

func (c *Conn) frame(line string, b *bufio.Reader) error {
	f := strings.Split(line, " ")
	arg := func(i int) string {
		if i < len(f) {
			return f[i]
		}
		return ""
	}
	num := func(i int) int64 {
		n, _ := strconv.ParseInt(arg(i), 10, 64)
		return n
	}
	id := int(num(1))
	c.mu.Lock()
	job := c.jobs[id]
	c.mu.Unlock()
	switch f[0] {
	case "E":
		c.mu.Lock()
		ch := c.answers[id]
		delete(c.answers, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- answer{int(num(2)), decode(arg(3))}
		}
	case "O", "T":
		n := num(2)
		if n < 0 || n > 1<<30 {
			return fmt.Errorf("bad frame %q", line)
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(b, data); err != nil {
			return err
		}
		if job != nil {
			job.data(data, f[0] == "T")
		}
	case "Z":
		if job != nil {
			job.size(num(2))
		}
	case "X":
		c.mu.Lock()
		delete(c.jobs, id)
		c.mu.Unlock()
		if job != nil {
			job.size(num(3))
			job.finish(Result{Code: int(num(2))})
		}
	case "Q":
		args := strings.Split(decode(arg(3)), "\x00")
		args = args[:len(args)-1] // each argument ends with a zero byte
		go func() {
			out, code := "", 1
			if c.opt.Request != nil {
				out, code = c.opt.Request(int(num(2)), args)
			}
			text := "-"
			if out != "" {
				text = base64.StdEncoding.EncodeToString([]byte(out))
			}
			c.write(fmt.Sprintf("A %s %d %s\n", f[1], code, text))
		}()
	}
	return nil
}

// ask sends a command and waits for its E frame.
func (c *Conn) ask(ctx context.Context, op, args string) (answer, error) {
	ch := make(chan answer, 1)
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	c.answers[id] = ch
	c.mu.Unlock()
	if err := c.write(fmt.Sprintf("%s %d %s\n", op, id, args)); err != nil {
		return answer{}, c.lostErr()
	}
	select {
	case a := <-ch:
		return a, nil
	case <-c.lost:
		return answer{}, c.lostErr()
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.answers, id)
		c.mu.Unlock()
		return answer{}, ctx.Err()
	}
}

func (c *Conn) lostErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	return ErrLost
}

// Alive reports whether the connection still stands.
func (c *Conn) Alive() bool {
	select {
	case <-c.lost:
		return false
	default:
		return true
	}
}

// Check runs bash -n on a script. problem is empty if it passed.
func (c *Conn) Check(ctx context.Context, script string) (problem string, err error) {
	if strings.IndexByte(script, 0) >= 0 {
		return "the script contains a zero byte", nil
	}
	a, err := c.ask(ctx, "C", escape(script))
	if err != nil || a.code == 0 {
		return "", err
	}
	if a.text == "" {
		return "bash -n failed", nil
	}
	return strings.TrimSpace(a.text), nil
}

// ReadFile reads a file in the session's folder, at most max bytes. ok is
// false if there is none.
func (c *Conn) ReadFile(ctx context.Context, name string, max int) (text string, ok bool, err error) {
	a, err := c.ask(ctx, "G", fmt.Sprintf("%s %d", escape(name), max))
	return a.text, err == nil && a.code == 0, err
}

// WriteFile writes a file in the session's folder. With onlyNew an existing
// file is left as it is.
func (c *Conn) WriteFile(ctx context.Context, name, text string, onlyNew bool) error {
	mode := "put"
	if onlyNew {
		mode = "new"
	}
	a, err := c.ask(ctx, "W", fmt.Sprintf("%s %s %s", escape(name), mode, escape(strings.ReplaceAll(text, "\x00", ""))))
	if err == nil && a.code != 0 {
		err = fmt.Errorf("%s/%s can't be written", c.Dir, name)
	}
	return err
}

// Result is how a script ended.
type Result struct {
	Code int
	Lost bool // the connection went away while it ran
}

// Job is a running script.
type Job struct {
	ID int

	conn   *Conn
	onData func(data []byte, tail bool)
	onSize func(total int64)
	done   chan struct{}
	once   sync.Once
	result Result
}

func (j *Job) data(b []byte, tail bool) {
	if j.onData != nil {
		j.onData(b, tail)
	}
}

func (j *Job) size(n int64) {
	if j.onSize != nil {
		j.onSize(n)
	}
}

func (j *Job) finish(r Result) {
	j.once.Do(func() {
		j.result = r
		close(j.done)
	})
}

// Done is closed when the script has ended and all its output was reported.
func (j *Job) Done() <-chan struct{} { return j.done }

// Result returns how it ended, once Done is closed.
func (j *Job) Result() Result { return j.result }

// Kill ends the script and what it started: politely, after 3 seconds by force.
func (j *Job) Kill() { j.conn.write(fmt.Sprintf("K %d\n", j.ID)) }

// Run starts a script. name is the base name of its files: run/name.sh and
// out/name.txt in the session's folder. onData gets the first head bytes of
// output as they come and, at the end, up to the last tail bytes; onSize gets
// the size of the output so far. Both are called from one goroutine.
func (c *Conn) Run(name, script string, head, tail int64, onData func([]byte, bool), onSize func(int64)) (*Job, error) {
	j := &Job{conn: c, onData: onData, onSize: onSize, done: make(chan struct{})}
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return nil, c.err
	}
	c.nextID++
	j.ID = c.nextID
	c.jobs[j.ID] = j
	c.mu.Unlock()
	if err := c.write(fmt.Sprintf("R %d %s %d %d %s\n", j.ID, name, head, tail, escape(script))); err != nil {
		return nil, c.lostErr()
	}
	return j, nil
}

// Close ends the connection. Scripts that still run are killed.
func (c *Conn) Close() {
	c.stdin.Close()
	go func() {
		select {
		case <-c.lost:
		case <-time.After(5 * time.Second):
			c.cmd.Process.Kill()
		}
	}()
}
