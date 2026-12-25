// Package shell is a host.Runner: it runs a session's programs where its run
// context says, on this machine, over SSH, in a container, or through a chain
// of those. Its far end is one ordinary bash, runner.sh. docs/ARCHITECTURE.md,
// section 4, is its contract.
package shell

import (
	"bufio"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/desx/bittle/host"
)

//go:embed runner.sh
var script string

// Options describe where programs run, and their limits.
type Options struct {
	Hops     []Hop // from ParseContext; none is this machine
	Programs Programs
	Workdir  string // where programs start; "" is the home directory
	// Folder is the session's own folder below Workdir, with forward
	// slashes: "" is .bittle/sN, N the session's number. The runner keeps
	// its control files there and kills what an earlier runner left in it,
	// so each session needs its own: a folder another live session's runner
	// holds is refused.
	Folder string
	// Env is all the environment that programs get, besides the basic
	// variables of the far end and the runner's own BITTLE_*.
	Env []string
	// The ssh hops at the start of a chain each run here, as their own ssh
	// (see command). SSHEnv(n, of) gives hop n of those of what its ssh
	// needs, such as its askpass; every hop's goes into the outermost ssh's
	// environment, so names must not clash (secret.Env's don't). Hop n's ssh
	// also gets BITTLE_SSH_HOP=n. SSHOptions(n) are hop n's options, such as
	// its known hosts.
	SSHEnv     func(hop, of int) []string
	SSHOptions func(hop int) []string
	// SSHStarted, if set, is told the pid of the outermost ssh of a chain
	// once it has started, and all that SSHEnv gave for its hops, so the
	// application can tie its askpass tokens to that process (secret.Bind).
	// The function it returns is called once: true when the run context
	// is ready, so every login worked, false when the dial failed.
	SSHStarted func(pid int, env []string) (done func(ok bool))
	MaxOutput  int64 // a program is killed past this; default 100 GB
	MinFree    int64 // or when the disk has less free; default 10 GB
}

const (
	headSize    = 2000
	chunkSize   = 256 << 10 // of an answer
	window      = 8         // chunks of an answer on the way, each in its own slot file
	killWait    = 5 * time.Second
	dialTimeout = 2 * time.Minute
	lostWhy     = "lost: the connection to the run context was lost"
	// With an askpass every dial may ask the person, so a dial after a
	// failed one waits, from 2 s doubling to a minute, and after maxFails
	// failures in a row that got past the connect, none is tried again.
	maxFails = 5
)

// Local runs programs on this machine.
func Local() func(host.RunnerConfig) (host.Runner, error) { return Runner(Options{}) }

var word = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// Runner makes a session's runner. It connects when the first program runs,
// and again when a program runs after the connection was lost.
func Runner(o Options) func(host.RunnerConfig) (host.Runner, error) {
	if o.MaxOutput == 0 {
		o.MaxOutput = 100e9
	}
	if o.MinFree == 0 {
		o.MinFree = 10e9
	}
	return func(c host.RunnerConfig) (host.Runner, error) {
		if c.Prefix == "" {
			c.Prefix = "bittle"
		}
		if !word.MatchString(c.Prefix) {
			return nil, fmt.Errorf("shell: the prefix %q is not a plain word", c.Prefix)
		}
		for _, w := range c.Words {
			if !word.MatchString(w) {
				return nil, fmt.Errorf("shell: the word %q is not a plain word", w)
			}
		}
		if c.Tail <= 0 {
			c.Tail = 8000
		}
		o := o // each session's own
		if o.Folder == "" {
			o.Folder = fmt.Sprintf(".bittle/s%d", c.Session)
		}
		if err := checkFolder(o.Folder); err != nil {
			return nil, err
		}
		r := &runner{o: o, cfg: c, stop: make(chan struct{})}
		if err := hold(r); err != nil {
			return nil, err
		}
		return r, nil
	}
}

// checkFolder refuses a folder that is not a plain path below the working
// directory: the runner deletes files in it.
func checkFolder(f string) error {
	if f == "" || strings.HasPrefix(f, "/") || strings.Contains(f, "\\") {
		return fmt.Errorf("shell: the folder %q is not a path below the working directory", f)
	}
	for _, part := range strings.Split(f, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("shell: the folder %q is not a plain path below the working directory", f)
		}
	}
	return nil
}

// held is which session's live runner holds each folder in this process,
// by where it runs, its working directory and its folder. runner.sh also
// takes a lock in the folder, for runners of other processes.
var held = struct {
	sync.Mutex
	m map[string]*runner
}{m: map[string]*runner{}}

func (r *runner) place() string {
	var hops []string
	for _, h := range r.o.Hops {
		hops = append(hops, fmt.Sprint(h))
	}
	return strings.Join(hops, "|") + "\x00" + r.o.Workdir + "\x00" + r.o.Folder
}

// hold takes the runner's folder; a runner of the same session takes it
// over, since the host makes a new one before it closes the old.
func hold(r *runner) error {
	held.Lock()
	defer held.Unlock()
	if old := held.m[r.place()]; old != nil && old.cfg.Session != r.cfg.Session && !old.closed() {
		return fmt.Errorf("shell: the folder %s is session %d's; each session needs its own (Options.Folder)", r.o.Folder, old.cfg.Session)
	}
	held.m[r.place()] = r
	return nil
}

type runner struct {
	o    Options
	cfg  host.RunnerConfig
	dial sync.Mutex    // one dial at a time; Close does not wait for it
	stop chan struct{} // closed by Close, which also ends a dial
	mu   sync.Mutex
	conn *conn

	fails  int       // dials in a row that failed after the connect (under dial)
	failed int       // dials in a row that failed at all
	next   time.Time // no dial before this
}

var errClosed = errors.New("the runner is closed")

func (r *runner) closed() bool {
	select {
	case <-r.stop:
		return true
	default:
		return false
	}
}

// Run starts a program. Only a dial waits, for at most dialTimeout or until
// Close; nothing waits for a command or for the far end to read.
func (r *runner) Run(n int, program string, env []string) (host.Job, error) {
	r.dial.Lock()
	defer r.dial.Unlock()
	r.mu.Lock()
	c := r.conn
	r.mu.Unlock()
	if r.closed() {
		return nil, errClosed
	}
	if c == nil || !c.alive() {
		asks := LocalSSH(r.o.Hops) > 0 && r.o.SSHEnv != nil
		if asks && r.fails >= maxFails {
			return nil, fmt.Errorf("not tried again: the last %d logins to the run context failed, and each may have asked the person", r.fails)
		}
		if wait := time.Until(r.next); asks && wait > 0 {
			return nil, fmt.Errorf("the last login to the run context failed; the next try is allowed in %s", wait.Round(time.Second))
		}
		var err error
		c, err = dial(r.o, r.cfg, r.stop)
		if asks && err != errClosed {
			if err == nil {
				r.failed, r.fails = 0, 0
			} else if r.failed++; !beforeLogin(err.Error()) {
				r.fails++
			}
			r.next = time.Now().Add(min(time.Second<<min(r.failed, 6), time.Minute))
		}
		if err != nil {
			return nil, err
		}
		r.mu.Lock()
		r.conn = c
		r.mu.Unlock()
		if r.closed() { // Close came while it dialled
			c.close()
			return nil, errClosed
		}
	}
	return c.run(n, program, env)
}

// Close ends the connection, and with it every program; it does not wait.
func (r *runner) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed() {
		close(r.stop)
	}
	held.Lock()
	if held.m[r.place()] == r {
		delete(held.m, r.place())
	}
	held.Unlock()
	if r.conn != nil {
		r.conn.close()
	}
	return nil
}

// conn is one connection to a runner.sh.
type conn struct {
	o     Options
	cfg   host.RunnerConfig
	dir   string // the session's folder at the far end
	cmd   *exec.Cmd
	stdin io.WriteCloser
	wmu   sync.Mutex // the queue of what goes to stdin, so no one waits to write
	queue [][]byte
	wake  chan struct{}

	mu     sync.Mutex
	nextID int
	jobs   map[int]*job
	asks   map[string]*ask
	stderr []string      // the last lines, for an error message
	lost   chan struct{} // closed when the connection ends
}

// beforeLogin is true for ssh's messages from before any login question,
// as tunnel's.
func beforeLogin(stderr string) bool {
	for _, m := range []string{"ssh: connect to host ", "ssh: Could not resolve hostname",
		"kex_exchange_identification:", "Connection timed out during banner exchange"} {
		if strings.Contains(stderr, m) {
			return true
		}
	}
	return false
}

// environ is the clean environment of the first program in the chain, and
// of it what SSHEnv gave.
func environ(o Options) (env, ask []string) {
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "PATH", "HOME", "USER", "LANG", "TERM", "SHELL", "SYSTEMROOT": // the last for Windows
			env = append(env, kv)
		}
	}
	if n := LocalSSH(o.Hops); n > 0 {
		if v, ok := os.LookupEnv("SSH_AUTH_SOCK"); ok {
			env = append(env, "SSH_AUTH_SOCK="+v)
		}
		for hop := 1; hop <= n && o.SSHEnv != nil; hop++ {
			ask = append(ask, o.SSHEnv(hop, n)...)
		}
		env = append(append(env, ask...), fmt.Sprintf("%s=%d", hopEnv, n))
	}
	return env, ask
}

// lines escapes a list for the runner, one item a line; items with a line
// break are left out.
func lines(list []string) string {
	var keep []string
	for _, s := range list {
		if !strings.ContainsAny(s, "\r\n") && s != "" {
			keep = append(keep, s)
		}
	}
	return escape(strings.Join(keep, "\n"))
}

// dial starts the runner and waits until it is ready.
func dial(o Options, cfg host.RunnerConfig, stop <-chan struct{}) (*conn, error) {
	argv := command(o.Hops, o.Programs, o.SSHOptions)
	c := &conn{o: o, cfg: cfg, jobs: map[int]*job{}, asks: map[string]*ask{}, lost: make(chan struct{}), wake: make(chan struct{}, 1)}
	c.cmd = exec.Command(argv[0], argv[1:]...)
	var ask []string
	c.cmd.Env, ask = environ(o)
	stdin, err1 := c.cmd.StdinPipe()
	stdout, err2 := c.cmd.StdoutPipe()
	stderr, err3 := c.cmd.StderrPipe()
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}
	c.stdin = stdin
	if err := c.cmd.Start(); err != nil {
		return nil, fmt.Errorf("can't start the run context: %w", err)
	}
	done := func(bool) {}
	if o.SSHStarted != nil && len(ask) > 0 {
		if d := o.SSHStarted(c.cmd.Process.Pid, ask); d != nil {
			done = d
		}
	}
	ready := make(chan error, 1)
	errDone := make(chan struct{})
	go c.readErr(stderr, errDone)
	go c.read(stdout, ready, errDone)
	go c.pump()
	var err error
	// The runner's text has no zero byte; one ends it.
	c.send(script+"\x00", fmt.Sprintf("I %s %s %s %s %s\n", escape(o.Workdir), escape(o.Folder),
		escape(cfg.Prefix), lines(cfg.Words), lines(o.Env)))
	select {
	case err = <-ready:
	case <-time.After(dialTimeout):
		err = errors.New("the run context did not answer")
	case <-stop:
		err = errClosed
	}
	done(err == nil)
	if err != nil {
		c.stdin.Close()
		c.cmd.Process.Kill() // it may wait for an answer nobody will give
		return nil, err
	}
	return c, nil
}

// send queues lines and data for the far end, in order; it never blocks.
// What waits is bounded: answers send a chunk only for a credit.
func (c *conn) send(parts ...string) {
	c.wmu.Lock()
	for _, p := range parts {
		c.queue = append(c.queue, []byte(p))
	}
	c.wmu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// pump writes the queue to the far end until the connection ends.
func (c *conn) pump() {
	for {
		select {
		case <-c.wake:
		case <-c.lost:
			return
		}
		c.wmu.Lock()
		q := c.queue
		c.queue = nil
		c.wmu.Unlock()
		for _, b := range q {
			if _, err := c.stdin.Write(b); err != nil {
				c.stdin.Close() // the far end sees its end, and stops
				return
			}
		}
	}
}

func (c *conn) alive() bool {
	select {
	case <-c.lost:
		return false
	default:
		return true
	}
}

// readErr collects messages, and handles the notices of the runner and of
// the programs' commands (see runner.sh).
func (c *conn) readErr(r io.Reader, done chan struct{}) {
	defer close(done)
	b := bufio.NewReader(r)
	for {
		line, err := b.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if rest, ok := strings.CutPrefix(line, "BITTLE-"); ok {
			op, id, _ := strings.Cut(rest, " ")
			c.mu.Lock()
			a := c.asks[id]
			c.mu.Unlock()
			switch {
			case op == "a" && a != nil:
				select {
				case a.credits <- struct{}{}:
				default: // more than were taken
				}
			case op == "g" && a != nil:
				a.end()
			case op == "N" || op == "P":
				c.send(rest + "\n")
			}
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
func (c *conn) read(r io.Reader, ready chan<- error, errDone <-chan struct{}) {
	b := bufio.NewReaderSize(r, 64<<10)
	started := false
	for {
		line, err := b.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if !started {
			// A login shell may print a greeting first.
			if v, ok := strings.CutPrefix(line, "BITTLE-H "); ok {
				_, c.dir, _ = strings.Cut(decode(v), "\n")
				started = true
				ready <- nil
			} else if v, ok := strings.CutPrefix(line, "BITTLE-F "); ok {
				ready <- errors.New(decode(v))
				started = true
			}
			continue
		}
		if c.frame(line, b) != nil {
			break
		}
	}
	select { // the last words usually say why
	case <-errDone:
	case <-time.After(200 * time.Millisecond):
	}
	c.mu.Lock()
	why := errors.New("the run context ended")
	if len(c.stderr) > 0 {
		why = fmt.Errorf("the run context ended: %s", strings.Join(c.stderr, "; "))
	}
	jobs := c.jobs
	c.jobs = map[int]*job{}
	close(c.lost)
	c.mu.Unlock()
	for _, j := range jobs {
		j.finish(-1, lostWhy)
	}
	if !started {
		ready <- why
	}
	c.stdin.Close()
	c.cmd.Wait()
}

func decode(s string) string {
	b, _ := base64.StdEncoding.DecodeString(s)
	return string(b)
}

func (c *conn) frame(line string, b *bufio.Reader) error {
	f := strings.Split(line, " ")
	num := func(i int) int64 {
		if i >= len(f) {
			return 0
		}
		n, _ := strconv.ParseInt(f[i], 10, 64)
		return n
	}
	c.mu.Lock()
	j := c.jobs[int(num(1))]
	c.mu.Unlock()
	switch f[0] {
	case "O":
		n := num(3)
		if n < 0 || n > 1<<30 {
			return fmt.Errorf("bad frame %q", line)
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(b, data); err != nil {
			return err
		}
		if j != nil {
			j.data(num(2), data)
		}
	case "Z":
		if j != nil && j.grew(num(2)) > c.o.MaxOutput {
			j.limit("killed: its output passed " + size(c.o.MaxOutput))
		}
	case "X":
		if j != nil {
			c.mu.Lock()
			delete(c.jobs, j.id)
			c.mu.Unlock()
			j.grew(num(3))
			j.finish(int(num(2)), "")
		}
	case "D":
		if num(1)*1024 < c.o.MinFree {
			c.mu.Lock()
			for _, j := range c.jobs {
				j.limit("killed: less than " + size(c.o.MinFree) + " free on the disk")
			}
			c.mu.Unlock()
		}
	case "Q":
		if len(f) == 5 {
			c.answer(f[1], int(num(2)), decode(f[3]), decode(f[4]))
		}
	}
	return nil
}

// size writes a number of bytes as the limits are usually given.
func size(n int64) string {
	for _, u := range []struct {
		n    int64
		name string
	}{{1e12, "TB"}, {1e9, "GB"}, {1e6, "MB"}, {1e3, "kB"}} {
		if n >= u.n && n%u.n == 0 {
			return fmt.Sprintf("%d %s", n/u.n, u.name)
		}
	}
	return fmt.Sprintf("%d bytes", n)
}

func (c *conn) run(n int, program string, env []string) (host.Job, error) {
	j := &job{c: c, n: n, done: make(chan struct{})}
	j.file = fmt.Sprintf("%s/out/%d.txt", c.dir, n)
	c.mu.Lock()
	if !c.alive() { // read has finished every job it knew
		c.mu.Unlock()
		return nil, errors.New(strings.TrimPrefix(lostWhy, "lost: "))
	}
	c.nextID++
	j.id = c.nextID
	c.jobs[j.id] = j
	c.mu.Unlock()
	c.send(fmt.Sprintf("R %d %d %d %d %s %s\n", j.id, n, headSize, c.cfg.Tail, lines(env), escape(program)))
	return j, nil
}

// close ends the connection: at the end of its stdin, runner.sh ends every
// program, by force after a grace. If it does not end, it is killed here.
func (c *conn) close() {
	c.stdin.Close()
	go func() {
		select {
		case <-c.lost:
		case <-time.After(killWait):
			c.cmd.Process.Kill()
		}
	}()
}

// ask is a command that a program called, while it is answered.
type ask struct {
	credits chan struct{}
	gone    chan struct{} // the asker or its program ended
	once    sync.Once
}

func (a *ask) end() { a.once.Do(func() { close(a.gone) }) }

// answer runs a command for a program. The first - among the arguments is
// what the program gave on stdin, which is also the command's stdin.
func (c *conn) answer(id string, run int, payload, stdin string) {
	args := strings.Split(payload, "\x00")
	args = args[:len(args)-1] // each argument ends with a zero byte
	in := stdin
	for i, a := range args {
		if a == "-" {
			args[i], in = in, ""
		}
	}
	a := &ask{credits: make(chan struct{}, window), gone: make(chan struct{})}
	for i := 0; i < window; i++ {
		a.credits <- struct{}{}
	}
	c.mu.Lock()
	j := c.jobs[run]
	c.asks[id] = a
	if j != nil {
		j.asks = append(j.asks, a)
	}
	c.mu.Unlock()
	go func() {
		code := 1
		if j != nil && c.cfg.Commands != nil {
			w := &answerWriter{c: c, id: id, a: a}
			code = c.cfg.Commands(j.n, args, strings.NewReader(stdin), w)
			w.flush()
		}
		c.send(fmt.Sprintf("Y %s %d\n", id, code))
		c.mu.Lock()
		delete(c.asks, id)
		c.mu.Unlock()
	}()
}

// answerWriter streams an answer in chunks, with only a few on the way. A
// chunk is a line, A ask slot size, then its bytes; a slot's file is reused
// once its credit has come back, when the asker has read it.
type answerWriter struct {
	c   *conn
	id  string
	a   *ask
	seq int
	buf []byte
	err error
}

var errGone = errors.New("the program that asked has ended")

func (w *answerWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 && w.err == nil {
		k := min(len(p), chunkSize-len(w.buf))
		w.buf = append(w.buf, p[:k]...)
		p = p[k:]
		if len(w.buf) == chunkSize {
			w.flush()
		}
	}
	if w.err != nil {
		return 0, w.err
	}
	return n, nil
}

func (w *answerWriter) flush() {
	if len(w.buf) == 0 || w.err != nil {
		return
	}
	select {
	case <-w.a.credits:
		w.c.send(fmt.Sprintf("A %s %d %d\n", w.id, w.seq%window, len(w.buf)), string(w.buf))
		w.seq++
	case <-w.a.gone:
		w.err = errGone
	case <-w.c.lost:
		w.err = errGone
	}
	w.buf = w.buf[:0]
}

// job is one running program.
type job struct {
	c    *conn
	id   int // in the protocol
	n    int // the host's number
	file string
	done chan struct{}
	once sync.Once

	mu         sync.Mutex
	head, tail []byte
	end, size  int64 // where the data seen so far ends; the output's size
	outs       []func([]byte)
	why        string // set when the runner kills it
	killed     bool
	asks       []*ask
	result     host.Result
}

func (j *job) File() string          { return j.file }
func (j *job) Done() <-chan struct{} { return j.done }
func (j *job) Result() host.Result   { return j.result }

func (j *job) Output(fn func([]byte)) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.outs = append(j.outs, fn)
}

func (j *job) Size() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.size
}

// data takes output from an offset: the head, the tail and live output.
func (j *job) data(from int64, b []byte) {
	j.mu.Lock()
	if have := int64(len(j.head)); from <= have && have < headSize {
		j.head = append(j.head, b[min(have-from, int64(len(b))):min(int64(len(b)), headSize-from)]...)
	}
	if from != j.end {
		j.tail = j.tail[:0] // a gap: only what follows it is the end
	}
	j.tail = append(j.tail, b...)
	if extra := len(j.tail) - j.c.cfg.Tail; extra > 0 {
		j.tail = append(j.tail[:0], j.tail[extra:]...)
	}
	j.end = from + int64(len(b))
	outs := j.outs
	j.mu.Unlock()
	for _, fn := range outs {
		fn(b)
	}
}

func (j *job) grew(n int64) int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.size = max(j.size, n)
	return j.size
}

// limit kills the program for a reason that its result gives.
func (j *job) limit(why string) {
	j.mu.Lock()
	if j.why == "" {
		j.why = why
	}
	j.mu.Unlock()
	j.Kill()
}

// Kill ends the program and what it started: politely, after 3 seconds by
// force. If the far end does not report the end in time, it ends here.
func (j *job) Kill() {
	j.mu.Lock()
	again := j.killed
	j.killed = true
	j.mu.Unlock()
	if again {
		return
	}
	time.AfterFunc(killWait, func() { j.finish(-1, "lost: it did not end after it was killed") })
	j.c.send(fmt.Sprintf("K %d\n", j.id))
}

func (j *job) finish(code int, why string) {
	j.once.Do(func() {
		j.mu.Lock()
		if why == "" {
			why = j.why
		}
		j.result = host.Result{Code: code, Head: string(j.head), Tail: string(j.tail), Size: j.size, Why: why}
		asks := j.asks
		j.mu.Unlock()
		for _, a := range asks {
			a.end()
		}
		close(j.done)
	})
}
