//go:build unix

package kernel

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	trak "github.com/desx/trak/go"
)

// harness is the program around the sessions: one loop that takes typed lines,
// pieces of replies, ends of programs, calls of commands and the timers.
type harness struct {
	do       chan func() // everything that happens comes through here
	sessions []*session
	current  *session
	file     *trak.Writer
	config   Config
	model    func() adapter
	system   string
	limit    int  // tokens
	tail     int  // bytes
	maxOut   size // of one program's output file
	minFree  size // on the disk of the output files
	maxReply size // of one reply
	key      string

	work, dir, outputs, record string
	env                        []string

	started time.Time
	base    int // the clock's first second
	scale   float64

	terminal, dim, inLine, eof, quit, aborted, trace, unfence bool
	code                                                      int
}

// The clock, in whole seconds. A scale above 1 makes them shorter, for tests.
func (h *harness) now() int { return h.base + int(time.Since(h.started).Seconds()*h.scale) }
func (h *harness) real(seconds int) time.Duration {
	return time.Duration(float64(seconds) / h.scale * float64(time.Second))
}

const openRouter = "https://openrouter.ai/api/v1"

// Main runs the harness, or one of the commands that programs call.
func Main() int {
	if name := filepath.Base(os.Args[0]); strings.HasPrefix(name, "bittle-") {
		for _, c := range commandNames {
			if name == c {
				return command(name, os.Args[1:])
			}
		}
	}
	h := &harness{do: make(chan func()), started: time.Now(), base: int(time.Now().Unix())}
	c := &h.config
	flag.IntVar(&c.inbox_grace_seconds, "grace", 5, "seconds a job may run before a waiting message brings a watchdog turn")
	flag.IntVar(&c.inference_silence_seconds, "silence", 120, "seconds without a piece of the reply before it is given up")
	flag.IntVar(&c.inference_retry_seconds, "retry", 10, "seconds before a failed request is sent again")
	flag.IntVar(&c.watchdog_default_seconds, "watchdog", 60, "seconds before the first look at a running job")
	flag.IntVar(&c.watchdog_min_seconds, "watchdog-min", 5, "least seconds the model can set")
	flag.IntVar(&c.watchdog_max_seconds, "watchdog-max", 1800, "most seconds the model can set")
	flag.IntVar(&c.watchdog_program_seconds, "watchdog-program", 20, "seconds a watchdog program may run")
	flag.IntVar(&h.limit, "limit", 100000, "tokens in the context before it is replaced by notes; 0 for never")
	flag.IntVar(&h.tail, "tail", 8000, "bytes of a program's output the model is shown")
	h.maxOut, h.minFree, h.maxReply = 100<<30, 10<<30, 256<<10
	flag.Var(&h.maxReply, "max-reply", "a reply longer than this is given up, as a failed request")
	flag.Var(&h.maxOut, "max-output", "a program whose output file grows past this is killed (K, M, G, T)")
	flag.Var(&h.minFree, "min-free", "programs are killed while less than this is free on the disk of their output")
	flag.Float64Var(&h.scale, "scale", 1, "run the clock this many times faster, for tests")
	flag.BoolVar(&h.trace, "trace", false, "print every event but INFERENCE_PET on stderr")
	model := flag.String("model", os.Getenv("BITTLE_MODEL"), "model name (or set BITTLE_MODEL)")
	url := flag.String("base-url", openRouter, "address of an OpenAI-compatible API")
	most := flag.Int("max-tokens", 0, "most tokens in a reply; 0 leaves it to the server")
	effort := flag.String("reasoning", "", "reasoning effort to ask for, such as none or low")
	envFile := flag.String("env-file", "", "read OPENROUTER_API_KEY from this file, for whatever -base-url says; the environment's is sent to OpenRouter only")
	flag.BoolVar(&h.unfence, "strip-fence", true, "take off a code fence around a whole reply before it is run")
	useFake := flag.Bool("fake", false, "use the fake model, which needs no key")
	system := flag.String("system", "", "file with a system prompt that replaces the built-in one")
	path := flag.String("trak", filepath.Join(".bittle", "bittle.trak"), "the file that keeps all sessions")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: %s [flags]\n", filepath.Base(os.Args[0]))
		flag.PrintDefaults()
		fmt.Fprintln(flag.CommandLine.Output(), "\n"+fakeHelp)
	}
	flag.Parse()
	if err := h.setUp(*model, *url, *most, *effort, *envFile, *useFake, *system, *path); err != nil {
		fmt.Fprintln(os.Stderr, h.scrub(err.Error()))
		return 1
	}
	return h.run()
}

func (h *harness) setUp(model, url string, most int, effort, envFile string, useFake bool, system, path string) error {
	if h.scale <= 0 || h.tail <= 0 || h.maxOut <= 0 || h.maxReply <= 0 || flag.NArg() > 0 {
		return errors.New("bad arguments; -h lists the flags")
	}
	url = strings.TrimRight(url, "/")
	if url == openRouter {
		h.key = os.Getenv("OPENROUTER_API_KEY")
	}
	if envFile != "" {
		key, err := keyFrom(envFile)
		if err != nil {
			return err
		}
		h.key = key
	}
	h.model = func() adapter { return completions{url, h.key, model, most, effort} }
	if useFake {
		h.model = func() adapter { return &fake{h: h} }
	} else if h.key == "" && url == openRouter {
		return errors.New("no key: set OPENROUTER_API_KEY or give -env-file; -fake and most local servers work without one")
	} else if model == "" {
		return errors.New("no model: give -model or set BITTLE_MODEL")
	}
	h.system = systemPrompt
	if system != "" {
		b, err := os.ReadFile(system)
		if err != nil {
			return err
		}
		h.system = string(b)
	}
	if b, err := os.ReadFile("AGENTS.md"); err == nil {
		h.system += "\n\nAGENTS.md in the working directory says:\n" + string(b)
	}

	var err error
	if h.work, err = os.Getwd(); err != nil {
		return err
	}
	if path, err = filepath.Abs(path); err != nil {
		return err
	}
	h.dir = filepath.Join(h.work, ".bittle")
	h.outputs = filepath.Join(h.dir, strings.TrimSuffix(filepath.Base(path), ".trak")+"-output")
	for _, d := range []string{h.outputs, filepath.Dir(path)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(h.dir, ".gitignore"), []byte("*\n"), 0o600); err != nil {
		return err
	}
	if h.file, err = trak.OpenWriter(path, schema, nil); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	h.record = path
	return h.load()
}

// keyFrom reads the key from NAME=value lines.
func keyFrom(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "export ")
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "OPENROUTER_API_KEY="); ok {
			if v = strings.Trim(strings.TrimSpace(v), `"'`); v != "" {
				return v, nil
			}
		}
	}
	return "", fmt.Errorf("%s has no OPENROUTER_API_KEY", path)
}

// scrub keeps the key out of everything that is written or shown.
func (h *harness) scrub(s string) string {
	if h.key == "" {
		return s
	}
	return strings.ReplaceAll(s, h.key, "[key]")
}

func (h *harness) run() int {
	defer h.file.Close()
	// The socket and the commands live in a folder of their own, since the
	// path of a socket must be short.
	tmp, err := os.MkdirTemp("", "bittle-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(tmp)
	socket := filepath.Join(tmp, "socket")
	l, err := net.Listen("unix", socket)
	self, err2 := os.Executable()
	if err = errors.Join(err, err2); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer l.Close()
	for _, c := range commandNames {
		if err := os.Symlink(self, filepath.Join(tmp, c)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "OPENROUTER_API_KEY=") && !strings.HasPrefix(v, "PATH=") {
			h.env = append(h.env, v)
		}
	}
	h.env = append(h.env, "PATH="+tmp+string(os.PathListSeparator)+os.Getenv("PATH"), "BITTLE_SOCKET="+socket)
	go h.serve(l)

	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	h.openTerminal()
	for _, s := range h.sessions {
		s.recover()
	}
	h.prompt()

	for !h.quit {
		if h.expire() {
			continue
		}
		var due <-chan time.Time
		if t := h.next(); t != 0 {
			due = time.After(h.real(t-h.base) - time.Since(h.started) + time.Millisecond)
		}
		select {
		case f := <-h.do:
			f()
		case <-due:
		case sig := <-signals:
			if sig != syscall.SIGINT || h.aborted {
				h.quit = true
				break
			}
			h.aborted = true
			h.say(nil, "[stopping; Ctrl-C again leaves]")
			h.current.abort()
		}
	}

	// What still runs ends here. The next start finds it in the record.
	h.leave(h.current)
	var left []*run
	for _, s := range h.sessions {
		s.kill_inference()
		for _, r := range []*run{s.job, s.dog} {
			if r != nil && r.group() != 0 {
				r.kill()
				left = append(left, r)
			}
		}
	}
	limit := time.After(1500 * time.Millisecond)
	for _, r := range left {
		for over := false; !over; {
			select {
			case <-r.ended:
				syscall.Kill(-r.group(), syscall.SIGKILL)
				over = true
			case <-h.do: // nobody listens any more
			case <-limit:
				over = true
			}
		}
	}
	if h.inLine {
		fmt.Println()
	}
	return h.code
}

func (s *session) timers() [3]struct{ at, kind int } {
	k := &s.kernel
	return [3]struct{ at, kind int }{{k.inference_timeout, INFERENCE_TIMEOUT}, {k.operational_timeout, OPERATIONAL_TIMEOUT}, {k.watchdog_timeout, WATCHDOG_TIMEOUT}}
}

// expire delivers one timeout that is due.
func (h *harness) expire() bool {
	for _, s := range h.sessions {
		for _, t := range s.timers() {
			if t.at != 0 && t.at <= h.now() {
				s.deliver(Event{kind: t.kind})
				return true
			}
		}
	}
	return false
}

// next is the earliest timer, 0 for none.
func (h *harness) next() int {
	next := 0
	for _, s := range h.sessions {
		for _, t := range s.timers() {
			if t.at != 0 && (next == 0 || t.at < next) {
				next = t.at
			}
		}
	}
	return next
}

func (h *harness) readLines() {
	for in := bufio.NewReader(os.Stdin); ; {
		line, err := in.ReadString('\n')
		h.do <- func() {
			h.line(strings.TrimSpace(line))
			if err != nil {
				h.eof = true
				h.endOfInput()
			}
		}
		if err != nil {
			if err != io.EOF {
				fmt.Fprintln(os.Stderr, err)
			}
			return
		}
	}
}
