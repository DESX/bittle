// Package host is the one host of Bittle's kernel: it keeps sessions in one
// trak file, runs each on a kernel.Machine, asks the model, runs the replies
// through a runner and records everything. docs/ARCHITECTURE.md, section 3,
// is its contract.
package host

import (
	"context"
	"io"
	"time"
)

// Model answers a conversation.
type Model interface {
	Chat(ctx context.Context, r Request, part func(text string)) (Reply, error)
}

// Request is one question to the model.
type Request struct {
	Kind      string    // "operational", "watchdog", "compaction"
	System    string    // the host's system prompt, then each module's Prompt
	Messages  []Message // the conversation, then the new prompt
	MaxTokens int       // a cap on the reply for weaker models; 0: none
}

// Message is one turn of the conversation. Role is "user" or "assistant".
type Message struct{ Role, Text string }

// Reply is the model's answer. Tokens is the size of the context, if known.
type Reply struct {
	Text   string
	Tokens int
}

// Runner runs one session's programs: here, over SSH, in a container.
type Runner interface {
	Run(n int, program string, env []string) (Job, error)
	Close() error // ends every program it runs
}

// Job is one running program.
type Job interface {
	File() string                // the full output, where the runner keeps it
	Output(fn func(part []byte)) // live output from now on, for a UI
	Size() int64                 // bytes written so far
	Done() <-chan struct{}       // closed at the end, even if the run context is gone
	Result() Result              // after Done
	Kill()                       // Done follows within a bounded time
}

// Result is how a program ended.
type Result struct {
	Code       int
	Head, Tail string // the first and last bytes of the output, each bounded
	Size       int64
	Why        string // set if the runner ended it: "lost", or an output or disk limit
}

// Commands answers the prefix commands that programs call. The answer streams
// to out; code is the command's exit code.
type Commands func(program int, args []string, stdin io.Reader, out io.Writer) (code int)

// Module is an opt-in part: what it adds to the prompt, the record and the
// commands, and what it wants to hear.
type Module struct {
	Name     string
	Prompt   string                                          // added to the system prompt
	Root     string                                          // trak fields it adds to the root object
	Session  string                                          // trak fields it adds to each session
	Types    string                                          // trak object types its fields use
	Check    func(s *Session, reply string) (problem string) // operational replies only; "" lets it run
	Started  func(s *Session, n int, kind, program string)   // a program was given to the runner
	Commands map[string]func(c Call) (code int)              // new words only
	Events   func(e Event)                                   // after each event is recorded
	// Words are commands that do nothing when bash runs them, such as the
	// start call that messaging reads from the reply itself.
	Words []string
}

// Call is one command a program called.
type Call struct {
	Session  *Session
	Program  int
	Watchdog bool // called from a watchdog program
	Args     []string
	Stdin    io.Reader
	Out      io.Writer // streams back to the program
}

// Event is something that happened, after it was recorded.
type Event struct {
	Session int
	Kind    string // a record list ("prompts", "replies", ...), or "part", "output", "state", "done"
	Path    string // the record item, if there is one
	Text    string // a reply's part, a program's output, done's text, the new state
}

// Gate holds a program until it may run, such as for a person's approval.
// ok false: it is not run, and run says why.
type Gate func(ctx context.Context, s *Session, program string) (run string, ok bool, err error)

// Options open a Host.
type Options struct {
	File    string // the trak file; created if missing
	Prefix  string // the command in programs; default "bittle"
	Modules []Module
	Spec    func(s *Session) (Spec, error) // at start, at resume, and after Reconfigure
	Gate    Gate                           // nil: every program runs at once
	Logf    func(format string, args ...any)
	Now     func() time.Time // the clock; default time.Now. Tests may speed it up.
}

// Spec is what a session runs with.
type Spec struct {
	Model  Model
	Runner func(c RunnerConfig) (Runner, error)
	Limits Limits
}

// RunnerConfig is what the host tells a session's runner.
type RunnerConfig struct {
	Session  int
	Prefix   string   // the command programs call
	Words    []string // words of it that do nothing, such as messaging's start
	Tail     int      // bytes of each output's end to keep in Result
	Commands Commands
}

// Limits are the kernel's times and the host's stops. Zero means the default.
type Limits struct {
	Grace, Silence, Retry                       time.Duration // the kernel's inbox grace, reply silence, retry wait
	Watchdog, WatchdogMin, WatchdogMax, Program time.Duration // first look; what the model may set; a watchdog program's time
	Context                                     int           // tokens before the conversation is replaced by notes; <0 never
	MaxTokens                                   int           // a cap on each reply, passed to the model; 0: none
	Shown                                       int           // bytes of a program's output the model is shown
	Fails, Same                                 int           // stops: failed requests, the same program in a row
}

// Defaults fills in what is zero.
func (l Limits) Defaults() Limits {
	set := func(p *time.Duration, d time.Duration) {
		if *p == 0 {
			*p = d
		}
	}
	set(&l.Grace, 5*time.Second)
	set(&l.Silence, 120*time.Second)
	set(&l.Retry, 10*time.Second)
	set(&l.Watchdog, 60*time.Second)
	set(&l.WatchdogMin, 5*time.Second)
	set(&l.WatchdogMax, 30*time.Minute)
	set(&l.Program, 20*time.Second)
	for _, p := range []struct {
		v *int
		d int
	}{{&l.Context, 100000}, {&l.Shown, 8000}, {&l.Fails, 5}, {&l.Same, 5}} {
		if *p.v == 0 {
			*p.v = p.d
		}
	}
	return l
}
