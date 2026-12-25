# Bittle: the agentic toolkit

This is the founding document. Every later change is checked against it: a change that breaks a rule here either changes this document first, with the reason, or does not go in.

Bittle is a toolkit for building agent applications. An agent here is a model whose every reply is a bash program and whose every input is that program's output. The toolkit has a small core, the kernel and one host around it, and opt-in modules. An application, such as Sophie, picks the modules it wants and adds little code of its own. Others will be built on other platforms from the same parts.

## 1. Principles

1. **The kernel is close to sacred.** `kernel/kernel.go` does not change by a single character. Its point is that a session can never reach a state where the model stops receiving new information: every reply is run, every program's end is reported, every message is delivered, and a long program is looked at. The kernel holds this only if its host keeps the rules in section 3.3. Ideas for the kernel go to [KERNEL-NOTES.md](KERNEL-NOTES.md), for the owner, never into the file.
2. **Everything else is a module that a host opts into.** A module is its own Go package or widget, with a narrow interface. No module imports another unless section 4 says so and why. The core switches no module on by default, and a host that wants one tool does not get the rest.
3. **An application is a choosy set of modules.** Its richness comes from what it picks, not from its own code. If an application needs real logic, that logic is a missing Bittle module.
4. **Easy to audit.** Each module below has a one-paragraph contract and a line budget. What was deleted is listed. The budgets count Go or JavaScript lines without tests. A module past its budget says why in [DECISIONS.md](DECISIONS.md). Readability comes before line count: no golfing.
5. **Two doors.** The person acts through an application's HTTP, behind `guard`. The agent acts only through the prefix commands its programs call. Neither door opens the other. No command lets the agent approve, accept, answer or configure anything that is meant for the person. Nothing the person's door needs, such as its token, is ever in a program's environment.

## 2. Layers

```
application (Sophie, the bittle command, term, an example)   picks modules and wires them
  modules (messaging, history, tunnel, secret, ...)          each optional, each its own package
    host                                                       the one host around the kernel
      kernel  (kernel.go, machine.go)                          the loop's decisions; no I/O
        trak                                                   the record, outside this repository
```

Imports go only downward. `kernel` uses only the standard library. `host` imports only `kernel` and trak. A module may import `host`. Nothing imports an application. Tests may import what they need; `host`'s tests use `backend`'s fake model.

## 3. The core

### 3.1 kernel (419 lines: kernel.go 253, machine.go 166)

`kernel.go` decides, for one session, what runs next: one `Session`, one `step(event, now)`, 12 events and 3 timers. `machine.go` exports it as `Machine` (`NewMachine(Settings, Driver)`; one method per event, such as `Inbox`, `InferenceDone`, `OperationalDone`, `Stop`, `Kill`, `Abort`; `Next` and `Expire` for the timers; `State` and `Restore` for a restart), with a `Driver` interface for the host's side. Nothing else is in this folder, besides their tests and the exhaustive check. The minimal harness that lived here is deleted: its host became `host`, its terminal `term`, and the rules its tests proved are `host`'s and `term`'s tests now (section 5).

### 3.2 host (budget 1,800)

`host` is the only host of the kernel. A `Host` keeps any number of sessions in one trak file, each on its own `kernel.Machine`, and all of them on one goroutine, the host's loop. Everything else posts to that loop:

- a reply, as it streams in;
- a program's output and its end;
- a command that a program calls;
- a message;
- a timer.

The host:

- builds each prompt from the conversation, the new messages and its own notes;
- asks the model;
- runs the reply as a program through the session's runner;
- runs a watchdog program while a long program goes on;
- replaces the conversation with the model's notes when the context is full, the kernel's own design;
- records everything as it happens, and resumes from the record after a crash.

It keeps two guards, which the minimal harness already had. Each ends in the defined stop of section 3.3, and each is shown to the person:

- a model that sends the same program again is warned the third time and stopped the fifth;
- after 5 failed requests in a row, the session stops.

The core stays small, dense and easy to trace. Once its basic settings are right, the kernel enforces the robust policy, whatever sits on top. Everything above it is there to make things nicer, or to carry messages. A choice that would add machinery for a rare edge is left out, and the limit is written down (section 3.4).

The host gives a program these commands, under a prefix, `bittle` by default:

| Command | Effect |
|---|---|
| `done [TEXT]` | In a job: when this program ends, wait for the user (kernel STOP). TEXT goes to the modules' `Events`; the host does nothing else with it. |
| `ok` | In a watchdog program: let the job go on (STOP from the watchdog). |
| `kill` | In a watchdog program: end the job (KILL). |
| `watchdog SECONDS` | When to look at this job next (SET_WATCHDOG). |
| `post TEXT` | A message to this session, later, from a program that keeps running (INBOX). |

A module adds new words. It can never take over one of these.

The host has no messaging to a person, no settings, no login and no HTTP. It knows a person only as the source of messages.

**Its interface**, in full. A module needs nothing else. (Changed 2026-12-24 to match the code after its review: `Spec.Runner` takes a `RunnerConfig`, since a runner needs the prefix, the no-op words and the tail size as well as the commands; `Module.Types` and `Module.Words`, `Options.Now`, the "note" event, `Limits.Kill`, `Event.Program` and `Event.Prompt` for the chat and web, `Session.Output` for a running job's output, and `Session.Err` with the state `broken` were needed and are now written down. `Session.Prefix` and `Session.Done` came with messaging, whose `Check` needs the prefix and whose `blocked` ends a task as `done` does. Added in the host's second review: `Limits.Start`, for a runner that never starts a program, and `Event.Version`, so a UI that got `lost` reads the record from where it was. Added with approve: `Session.Held`, so a gate can name the job it holds, which its `program` string can't, since the same text may come again. Added with messaging's second review: `Session.Note`, so a module can tell the person that something it should have recorded was not.)

```go
type Model interface {
	Chat(ctx context.Context, r Request, part func(text string)) (Reply, error)
}
type Request struct {
	Kind      string    // "operational", "watchdog", "compaction"
	System    string    // the host's system prompt, then each module's Prompt
	Messages  []Message // the conversation, then the new prompt
	MaxTokens int       // a cap on the reply for weaker models; 0, the default: none
}
type Message struct{ Role, Text string }      // Role: "user" or "assistant"
type Reply struct{ Text string; Tokens int } // Tokens: the size of the context, if the model says

// A Runner runs one session's programs: here, over SSH, in a container.
type Runner interface {
	Run(n int, program string, env []string) (Job, error) // env adds BITTLE_OUTPUT and the like
	Close() error // ends every program it runs
}
type Job interface {
	File() string                 // the full output, where the runner keeps it
	Output(fn func(part []byte))  // live output, from now on
	Size() int64                  // bytes written so far
	Done() <-chan struct{}        // closed at the end, even if the run context is gone
	Result() Result               // after Done
	Kill()                        // Done follows within a bounded time
}
type Result struct {
	Code       int
	Head, Tail string // the first and last bytes of the output, each bounded
	Size       int64
	Why        string // set if the runner ended it: "lost", or an output or disk limit
}
// Programs call commands; the runner hands them to this. It may wait for the host's loop.
type Commands func(program int, args []string, stdin io.Reader, out io.Writer) (code int)
type RunnerConfig struct {
	Session  int
	Prefix   string   // the command programs call
	Words    []string // words of it that do nothing, such as messaging's start
	Tail     int      // bytes of each output's end to keep in Result
	Commands Commands
}

type Module struct {
	Name     string
	Prompt   string // added to the system prompt
	PromptFor func(s *Session) string // asked before each request, on the loop; its text goes after Prompt. Quick, no Append
	Root     string // trak fields this module adds to the root object
	Session  string // trak fields it adds to each session
	Types    string // trak object types its fields use
	Check    func(s *Session, reply string) (problem string)  // operational replies only; "" lets it run
	Started  func(s *Session, n int, kind, program string)    // a program was given to the runner
	Commands map[string]func(c Call) (code int)               // new words only; done only with TakesDone
	TakesDone bool // Commands answers the host's done, ending the program with Session.Done: messaging, to tell its kinds of end apart (section 4)
	Events   func(e Event)                                    // after each event is recorded
	Words    []string // words that do nothing in bash, such as messaging's start
}

Open refuses a module that has one of the host's commands (done, ok, kill, watchdog, post) as a command or word, but for done with TakesDone, and two modules with the same word. A mistake in a module's Session or Types names the module and quotes its line. The host's system prompt is followed by each module's Prompt and PromptFor.
type Call struct {
	Session  *Session
	Program  int
	Watchdog bool // called from a watchdog program
	Args     []string
	Stdin    io.Reader
	Out      io.Writer // streams back to the program; nothing is held whole
}

type Options struct {
	File    string
	Prefix  string
	Modules []Module
	Spec    func(s *Session) (Spec, error) // at start, at load, and before the prompt after Reconfigure
	Gate    Gate                           // nil: every program runs at once
	Logf    func(format string, args ...any)
	Now     func() time.Time               // the clock; tests may speed it up
}
type Spec struct {
	Model  Model
	Runner func(c RunnerConfig) (Runner, error) // called off the loop, when a program first needs it
	Limits Limits // zero values: defaults
}
type Limits struct {
	Grace, Silence, Retry                       time.Duration // the kernel's: 5 s, 120 s, 10 s
	Watchdog, WatchdogMin, WatchdogMax, Program time.Duration // 60 s, 5 s, 30 min, 20 s
	Context                                     int           // tokens before compaction: 100,000; <0 never
	MaxTokens                                   int           // passed to the model; 0 none
	Shown                                       int           // bytes of output the model is shown: 8000
	Fails, Same                                 int           // the two guards: 5, 5
	Kill                                        time.Duration // a killed request or program is reported ended after this: 10 s
	Start                                       time.Duration // a program the runner has not started after this is reported lost: 3 min
}
func (l Limits) Defaults() Limits // the zero values filled in
// A Gate holds a program until it may run, such as for a person's approval.
type Gate func(ctx context.Context, s *Session, program string) (run string, ok bool, err error)

func Open(o Options) (*Host, error)
func (h *Host) Start(name string) (*Session, error)
func (h *Host) Session(n int) *Session
func (h *Host) Sessions() []*Session
func (h *Host) File() *trak.Writer // for reading; a module appends only through Session.Append, or Host.Append for a root list of its own
func (h *Host) Append(list string, items ...any) (version uint64, err error) // a Module.Root list: the items in one group, each with its event
func (h *Host) AppendThen(list string, then func(), items ...any) (version uint64, err error) // Append, and then runs on the loop once the group is written, before its events are told
func (h *Host) Subscribe(fn func(Event)) (cancel func())
func (h *Host) Close() error

func (s *Session) Number() int
func (s *Session) Path() string // "sessions.N" in the record
func (s *Session) Send(from, text string) // from: "user" or a module's name; a broken session drops it with a note, unrecorded

func (s *Session) Stop()                  // kernel ABORT
func (s *Session) SetWatchdog(seconds int) // only while a job runs; otherwise nothing
func (s *Session) Prefix() string          // the command programs call
func (s *Session) Done(program int, text string) error // the host's done, for a module's word such as messaging's blocked; from Commands only
func (s *Session) Note(text string)       // a "note" event for the person and a line in the log, from anywhere
func (s *Session) Reconfigure()          // Spec is asked again before the next prompt
func (s *Session) State() string         // idle, generating, running, watchdog, approval, waiting to retry, stopping, broken
func (s *Session) Err() error            // why a broken session stopped
func (s *Session) Held() (prompt, program int) // in the Gate: the prompt the held job's reply answers and the number it gets if it runs, from 1
func (s *Session) Append(list string, v any) error // from a hook: in the hook's record group, its event in order; elsewhere: written at once, its event later
// Output follows a running program: file holds its output, offset bytes of
// which the host has seen; fn gets each later part until cancel or the end.
func (s *Session) Output(program int, fn func(part []byte)) (file string, offset int64, cancel func(), ok bool)

type Event struct {
	Session int    // 0 for an item of a root list
	Kind    string // a record list ("prompts", "replies", "programs.N.end", ...), "root.LIST" for a root list's item, or "part", "output", "state", "done", "note", "lost"
	Path    string // the record item, if there is one
	Text    string // a reply's part, a program's output, done's TEXT, the state, a note for the person
	Program int    // on "output", "done", "programs" and its lists: the program's number, from 1
	Prompt  int    // on "part", "prompts" and "replies": the prompt the reply answers, from 1
	Version uint64 // the record's version as far as events have told it; never goes down
}
```

**Events, precisely.**

- Numbers count from 1 and the record's paths from 0: `Program` n is the item `programs.(n-1)`, `Prompt` n is `prompts.(n-1)`, and the replies to it have `prompt` n-1.
- `done` means the program asked for STOP: the session waits for the user once the program ends. The program may still run; its end is `programs.N.end`.
- `output` holds the parts of a program's output that came since the last one: while the loop is behind, one task per program waits, and its event holds what came meanwhile, up to 1 MiB; the file and `Session.Output` have it all. `Session.Output`'s offset is approximate, by what the program wrote while it began to follow.
- `root.LIST`, with `Session` 0 and the item's `Path`, is an item that `Host.Append` recorded in a module's root list (`Module.Root`), such as `settings` or `connections`: what belongs to the application and to no session. `Host.Append` puts its items in one record group and tells each once the group is written. Off the loop it waits for the loop, as `Start` does, and its events are told before it returns; from a hook it goes in the hook's group, as `Session.Append` does, and from `Events` in a group of its own. After `Close` it fails. Only a list a module declared in `Module.Root` is taken. `Host.AppendThen` is `Append` with a function that runs on the loop once the group is written and before any of its events is told to a module or a subscriber, and not at all if the group is not written: a module that keeps the list in memory changes its memory there, so whoever hears `root.LIST` and reads the module sees the change.
- `Version` is trak's version: every record item up to it has had its event, this one or one before. A subscriber that got `lost` subscribes again and reads each list after its last `Version` (`List.After`); it may read items it was already told of. An item that `Session.Append` writes off the loop holds `Version` below it until its own event is told, which may come after events of later items.

**Threads.** The loop never waits for a model, a runner or a subscriber.

- The host calls `Spec.Runner`, `Run`, `Kill` and `Close` off its loop and posts what they answer back to it. A program that is killed is reported ended after `Limits.Kill`. A program that the runner has not started after `Limits.Start` (3 min: an SSH dial, with a password a person types, can take 2) is reported ended as lost; a job the runner starts later is killed.
- A rule for any `Runner`: `Run`, `Kill` and `Close` must not wait for a command that a program has called, since a command may wait for the loop.
- `Options.Spec`, `Check`, `Started` and `Events` run on the loop. They must be quick and must never wait. `Events` runs for every event, each piece of a reply and of output too, so it must return at once for what it ignores. `Check` runs inside its event's record group, and `Session.Append` and `Host.Append` from it go in that group; `Started` and `Events` run after their group is written. From a hook, `Host.Start`, `Host.Close` and `Session.Done` return an error rather than wait for the loop that runs them. `Session.Append` from `Options.Spec` fails for a session not yet recorded. A module's `Commands` and the `Gate` run on their own goroutines and may block.
- Each subscriber has its own goroutine and a queue of 4096 events. A subscriber that falls that far behind is cut off: it gets one event of kind `lost` and no more, and it can subscribe again and read the record for what it missed.

**Reconfigure** never acts in the middle of the kernel's step. The new `Spec` is asked for before the next prompt, also while a job runs: the model and the limits are the new ones from that prompt on, the kernel's own times from the event after it, and the runner from the next job, since a watchdog program must run where its job runs.

**A broken session.** A session whose `Spec` fails when the file is opened is loaded as it was, but stopped: its state is `broken`, `Err` says why, and `Reconfigure` tries the `Spec` again and resumes it. A session whose record can't be written is stopped the same way, for good; if trak refuses a task's group without running it, every session stops. A broken or closed session records nothing more, not even a program's end, so its record stays as its kernel last saw it; a message sent to it is dropped with a note.

An application picks a model and a runner for each session through `Spec`. The model comes from `backend` or the application's own code, the runner from `shell`. The host has no default for either.

**The record.** One trak file holds every session as an item of `sessions`. Each session holds one list per kind, as trak's own guide for reading one session's history recommends:

| List | One item |
|---|---|
| `name` | its name, as it changes |
| `events` | a kernel event, written before the kernel gets it |
| `kernel` | the kernel's state after an event, if it changed, never for a piece of a reply; the last item is the current one. Its fields have defaults, so an item holds only what is set |
| `inbox` | a message: its source and text |
| `notes` | a line from the host to the model, such as "The user interrupted." |
| `prompts` | what was new to the model, and the turn's kind |
| `replies` | a reply, the prompt it answers, the context size, and its use: `run`, `not_run`, `refused`, `notes`, `dropped`, `failed` |
| `programs` | a program, its kind, the file of its full output once the runner has started it, and its end: how, code, seconds, bytes, and the bounded head and tail of its output |

A record damaged in the middle, with whole records after the damage, is refused by `Open` with the byte where the damage starts, and left as it is, since what follows may be recovered by hand; a torn end, which a crash leaves, is cut without a word. A module adds its own lists through `Module.Session` and `Module.Root`. The schema is written into the file, so `less` reads it. Appends that belong together go in one trak group, which survives a crash whole or not at all: everything one task of the loop writes, such as an event with what it caused and the kernel's state after it, a reply with its use, or a program's end with its event. Events are told only once their group is written. The record never holds a secret, and the host keeps a known key out of everything it writes or shows.

**Resuming.** Open reads only what this needs, whatever the size of the file. The last `kernel` item is the kernel's state. The conversation is the prompts whose replies were run, since the last notes. What was in flight is reported as over, in this order: the job, the watchdog program, then the request, as failed. A job that waited at the gate waits there again, if the host has a `Gate`: the gate is asked again with the same text and the same `Held`, and the model is told nothing of the restart. Without a `Gate`, or for a job that was being started, the model is told it was not run. A message that came while nothing was in flight is delivered again. A program can't be reattached. The runner kills what is left of the old one: `shell` keeps each program's process group in a file and kills those groups when it starts again. If the far end can't be reached, its programs may live on until it can, and the record says so.

### 3.3 Rules the host keeps, so the kernel's promise holds

1. **Every kill is followed by its done, within a bounded time.** That holds for the request, the job and the watchdog program, whatever the far end does. If a model ignores its context, or an ssh connection hangs, the host gives up on it after `Limits.Kill`, ends it locally, and reports the done anyway. A program the runner never starts, as when a dial hangs, is reported lost after `Limits.Start`, killed or not. A request that was out when the host stopped is reported failed on resume, and the kernel may kill it first without harm. Requests are numbered, so the late reply of one that was given up on is ignored. With all timers at zero after an `ABORT`, a missing done would leave the session unable to take any message.
2. **The Gate runs after `RunOperational` returns,** with a context that `Stop` and `KillOperational` cancel. A cancelled or rejected program is reported as done, and the person's no is told to the model, with the gate's reason. A program the gate changed runs as changed, and the next prompt says so and shows what ran ("The user edited your last program before it ran. This ran instead:", then the program, indented); the record's `programs` item holds what ran. While it waits, the session's state is `approval`. A look the kernel asks for meanwhile is answered by the host without the model: no watchdog program runs, the look ends at once with `STOP`, and the next look is armed. Meanwhile `InboxEmpty` says yes, so a message can't make the kernel ask for a look at once, again and again. When the gate lets the program run with a message waiting, the kernel gets `INBOX` again. The kernel's loop is never blocked.
3. **A refusal is a program that did not run.** When a module's `Check` refuses a reply, the host gives it the problem as the program's output and reports `OperationalDone` at once. The model learns why in the next prompt. The request is never resent unchanged. Only operational replies are checked. A watchdog reply is always run, since its time is short and the kernel wants an answer.
4. **Compaction is the kernel's.** After `NewContext` the context size is zero until a reply reports it, so `ContextFull` can't ask for a second compaction at once. A message that comes during a compaction waits and goes in the next prompt. A compaction is never stopped for it.
5. **The defined stop.** A guard stops a session like the person's Stop: a note says why, then `ABORT`. The reply that the Same guard stops is recorded as `refused` and runs nothing. The stop is shown to the person. Messages already waiting go to the model after it. Messages that went with failed requests were dropped with them, so the session goes idle, and a new message from the person clears the counters.
6. **The clock is wall-clock milliseconds since 1970,** recorded with each event, and it never goes back. A restored timer is therefore still right.
7. **The person's message is never lost to a dropped reply.** A message counts as waiting until a reply that answers it has come. If the kernel drops that reply, it counts as waiting again.

### 3.4 Limits, written down instead of built

- **A model that never answers,** such as with a wrong key: the session stops after 5 failed requests in a row, shows why, and goes idle. A new message tries again.
- **A compaction request that is itself too long** fails the same way, and the person sees the failure. The host does not shorten it. The remedy is a lower context limit, or a model with a larger window.
- **A model that keeps writing replies that a module refuses** is told why each time, so it keeps getting new information, which is the kernel's promise. The host does not stop it. Stop does.
- **No compaction** (`Limits.Context` < 0): Open reads the whole conversation since the start, since the next request sends it whole. It reads nothing else of the past, so Open costs what that one request costs.
- **Long replies.** There is no size limit on a reply, since models keep their replies short and the input is the real limit. `Request.MaxTokens` is the one optional cap, off by default.

## 4. Modules

Each module has a tiny example host under `examples/<module>/`. The example uses that module and nothing else besides `host`, `shell`, and `backend`'s fake model. Two examples belong to no module: `ask`, the whole program the README shows, and `restart`, a job that survives a kill of its host. Widgets are plain custom elements. Each module embeds its own widget files; `widgets` embeds the shared `bittle.css`, the table, and the chat with its compose box, and `widgets.Handler` serves them all under one path. Every widget imports `client.js` from `web` for fetch and the event stream, and uses `bittle.css` for the colours and the table look; that is the one shared dependency. Three import nothing: the table, whose requests go through the `BittleTable.request` seam that `client.js` sets; frame, which fetches nothing; and secret's widget, which its own handler serves and which asks it with plain `fetch`. A widget's server side is its module's `http.Handler`, which the application mounts behind `guard`.

The last column is the count on 2026-12-24, by the command in section 6: Go lines without tests, blank lines and comment lines, and JavaScript and CSS lines without blank and comment lines.

| Module | Imports, and why | Budget | Actual |
|---|---|---|---|
| `shell` | host: it is a `Runner` | 650 Go + 330 bash | about 910 + runner.sh 256 |
| `backend` | host: it is a `Model` | 800 | 507 |
| `messaging` | host | 200 | 462 |
| `history` | host | 500 + 150 JS | 1,012, no JS |
| `tunnel` | host, for its commands. Its Host and Origin checks are its own, not guard's (DECISIONS.md) | 500 + 120 JS | 881 + 248 JS + 30 CSS |
| `secret` | nothing | 350 + 120 JS | about 1,100 + 142 JS |
| `sshwire` | secret, shell, tunnel: it is the one place that knows all three | 80 | 57 |
| `frame` | nothing | 80 JS | 52 JS (and 3 Go that embed it) |
| `approve` | host: it is a `Gate` | 150 + 100 JS | 276 + 162 JS + 18 CSS |
| `settings` | host: it supplies `Spec`; shell, for run contexts and the default runner | 350 + 240 JS, with the new-session form | 571 + 285 JS |
| `connections` | host; backend, because a login becomes the headers its HTTP adapter sends | 550 + 200 JS | 920 + 160 JS |
| `web` | host | 350 + 250 JS (client.js) | 881 + 388 JS (client.js 149, status.js 77, sessions.js 162) |
| `guard` | nothing | 120 | 296 |
| `cli` | guard, for its token file and `LinkPath`; it talks to `web` and `history` over HTTP | 300 | 322 |
| `table` | client.js | 500 JS | 454 JS |
| `chat` | client.js | 600 JS + 150 CSS, and 120 JS for the compose box | 616 JS + 60 CSS, compose 109 JS |
| `widgets` | nothing; it embeds the table, the chat and `bittle.css` | none | 28 Go + 128 CSS |
| `term` | an application: host, shell; messaging, to show the agent's messages. Its model is the caller's (`bittle term` uses backend) | 300 | 264 |

**shell.** It runs a session's programs where its run context says: on this machine, over SSH, in a container, in WSL, or through a chain of those. Its far end is one ordinary bash process, `runner.sh`, which needs nothing installed. Prefix commands from a program travel back over the same connection, so they work at the far end too, and their answers stream back in chunks. The full output stays in a file there. The runner kills a program whose output passes a limit (100 GB by default) or whose disk falls below a floor (10 GB free); it checks the disk at the far end, every few seconds. Each program's process group is kept in a file, so a restart kills what is left. Programs start with a clean environment: no API key and no token of the person's door, only what the application names. The SSH hops at the start of a chain each run on this machine as their own ssh, each the `ProxyCommand` (with `-W`) of the next, so each gets the application's own options (`Options.SSHOptions(hop)`, such as `secret`'s pinned host-key checks) and its own askpass (`Options.SSHEnv(hop, of)`, usually `secret.Env` for that hop), and every one of them can ask for a password or a host key. Hop n's ssh runs with `BITTLE_SSH_HOP=n`. `Options.SSHStarted(pid, env)` tells the application the outermost ssh's pid, so it can bind the tokens to that process (`secret.Bind`); `sshwire.Wire.Shell` sets all three. With an askpass, a dial after a failed one waits, and after 5 failed logins in a row none is tried. An SSH hop after a container or WSL runs over there, in batch mode: it needs a key or an agent there. `shell.Local()` is the runner with no hops. `shell.LocalBash(Programs)` is the bash such a run uses (`Programs.Bash`, else on Windows Git for Windows' `bash.exe`, else `bash` on PATH), for an application that runs something else with the same bash.

**backend.** Model adapters that satisfy `host.Model`: `NewHTTP(HTTPOptions)` for an OpenAI-style chat-completions endpoint, streaming, and `NewFake(steps...)`, a scripted model for tests and examples. The HTTP adapter gives up on a reply that stops arriving (its silence limit, 120 s by default), returns at once when its context ends, and caps a reply's size. It holds no login: `HTTPOptions.Headers`, a function asked before each request, gives the headers, which is how `connections` plugs in. A key may instead come from an environment variable or a file the application names (`ReadKeyFile`: a regular file of at most 64 KiB, not through a symbolic link where the system can), and is never written down. No error text holds a header's value, and none holds an error body: only the status and the body's decoded `message` or `error.message`. In Go: `NewHTTP(HTTPOptions{URL, Model, Headers, KeyEnv, KeyFile, Body, Silence, MaxReply, Client})`, where `Body` adds fields such as `reasoning_effort`; `NewFake(Step...)` and `Replies(texts...)`; `LoginError`, `QuotaError` and `ErrSilent`, which `connections` reads; `ReadKeyFile` and `MaxKeyFile`.

**messaging** (a). This is talk with a chat window, which the kernel does not have. Its prompt fragment tells the model that every reply opens with the start call, `bittle start LEVEL "message"` (the prefix is the host's), which carries the message for the person. Its `Check` reads the start call from the reply's first line, after blank and comment lines, and refuses a reply without it, with a problem that shows a start call to copy. The one exception is a reply that is only `bittle done` or `bittle blocked`, with an optional TEXT, so a finished agent is not refused; such a reply runs nothing else: its TEXT has no `$(...)`, backticks, `${...}` or `$[...]`, it has no redirection, and nothing follows it but blank lines and comments, or the bodies of its heredocs, which start on the line after it and expand nothing unless their word is quoted. The start call is refused where bash would act on it or fail: a redirection, a heredoc, `<(...)`, a `(` or `)` outside quotes; and where its message would not read as written, or the reader would have to read what bash runs: `$(...)`, backticks, `${...}`, `$[...]` and `$'...'`, quoted or not. Its `Started` hook keeps the message until the record has the program, and its `Events` then records it in the session's `messages` list, with the program and the prompt it came from; that append is the event a UI follows. It also turns `LEVEL` (1 to 4) into a watchdog time through `SetWatchdog`: 10, 30, 120 and 240 seconds by default (`messaging.Levels()`), or `messaging.New(messaging.Options{Levels: ...})`'s. In bash the start call does nothing: messaging tells `shell` to make `start` a no-op word. `bittle chat TEXT` adds a message from the middle of a program, a watchdog program too, which is how a question typed while a job runs is answered. `bittle blocked TEXT` ends with a question, as `done` does, through `Session.Done`, and `done`'s TEXT becomes the last message; messaging answers `done` too, through `Session.Done` (the one module word that is also the host's), so each done event is known to be `done`'s or `blocked`'s. A message that can't be recorded from a hook is a note to the person (`Session.Note`). A message loses its control characters but newlines and tabs. A message's `prompt` is the prompt its program answers, after the program's end too; history's TURN of the same item is the last prompt before it was recorded. The two differ for a job's message after a watchdog turn: `prompt` is the job's, TURN the watchdog's. An application turns it on with `host.Options{Modules: []host.Module{messaging.Module()}}`. `messaging.Read(h, e)` reads the message a `messages` event tells of, so an application that shows them does not decode the record itself.

**history** (b). The whole session as plain text, before compactions too, read through trak and nothing else. Inside a program the model runs `bittle history KIND [flags]`. Each item is one line, `TURN TIME KIND text`, ready for grep:

```
$ bittle history all --range 3:5
3 2026-12-24T08:00:02Z compaction the user said hello⏎notes line
4 2026-12-24T08:00:02Z user Second MESSAGE
4 2026-12-24T08:00:02Z post program 1: background done
5 2026-12-24T08:00:03Z script #3 seq 3000
5 2026-12-24T08:00:03Z output #3 exit code 0, 3000 bytes, all in /tmp/bittle/sessions.0/3.out:⏎line 00000⏎line 00001⏎line 00002…
```

- **TURN** is the number of the prompt an item belongs to, from 1: what came after prompt N, and the messages that prompt N told the model (a message no prompt has told yet is in the next turn). **TIME** is when it was recorded, UTC, to the second.
- **The kinds:** `user`, the person's messages (the inbox, from `user`); `agent`, messaging's `messages` list if the session has one, read by name, not imported, or else the replies; `scripts`, the jobs, and `watchdog`, the watchdog programs, each as `#N` and its text; `outputs`, each program's end with the head and tail the record keeps, and the file that holds all of it; `compactions`, the notes that replaced the conversation; and `all`, these in the record's order, with messages from programs and modules as `post`, an output right after its program, a reply that a module's check refused (messaging's start rule, say) as `refused`, and without messaging the other replies that did not run.
- **One line:** a newline shows as `⏎`, and a text past 1,000 bytes is cut, saying how much more there is: the last line above ends `… (2611 bytes more: --full shows all)`.
- **The flags:** `--full` prints each item whole, after a line `=== TURN TIME KIND`; `--range A:B` (or `A:`, `:B`) and `--last N` pick turns; `--grep TEXT` keeps items that hold TEXT, in any case; `--session N` reads another session, only if the application allows it (`Options.Others`), since sessions may belong to different people's projects.
- Nothing found exits 1, as grep does. Output streams to the program as it is read, so 10,000 turns cost no more memory than one.

The prompt fragment says the tool exists, and tells the model to use it to recheck the user's own words, above all after a compaction. The application gives the module the host's file: `history.Module(history.Options{File: func() *trak.File { return h.File().File }})`. `history.Prompt` is its fragment, `Options.Others` allows `--session`, and `Options.Waiters` bounds the HTTP waits below.

The same items are HTTP pages, from `history.Handler(file)`, or `history.Options{File: ..., Waiters: N}.Handler()`, the same options as the module's, which the application mounts behind guard. `GET ?session=N` answers in the table widget's shape, with what the chat needs besides, such as:

```
{"total": 12000, "offset": 11950, "version": 1690231, "more": false, "turns": 11432,
 "columns": [{"name": "turn", "label": "Turn", "kind": "num"}, {"name": "time", ...}, {"name": "kind", ...}, {"name": "text", ...}],
 "rows": [{"id": "sessions.0.inbox.1999",
           "cells": {"turn": 11431, "time": 1766563200000, "kind": "user", "text": "...", "version": 1690101, "source": "user"}}]}
```

- `lists=` picks the record's lists, `inbox`, `messages`, `replies`, `programs`, and `agent` for messages or, without messaging, replies; `inbox,agent` by default. Rows are their items in the file's order. A row's `kind` is `user` or `post`, `agent`, `reply` or `compaction`, `script`, `watchdog` or `monitor`; a program's row also has its `program`, `how`, `bytes`, `file` and `output`; a message's row (`agent` from messaging) has messaging's kind as `message` (`start`, `chat`, `done`, `blocked`), `watchdog: true` if it came from a watchdog program, and its `program`.
- `version` is the next `after=`: the file's version as read, or, when `more` is true because `limit` left rows out, the last row's, so a page that follows skips nothing.
- `offset=O&limit=L` is a page: O from 0, or below 0 from the end, so `offset=-50` is the last 50; L up to 1,000, 100 by default. `offset` in the answer is the first row's index. (web's sessions list differs: its offset is never below 0, and its limit is at most 500; both default to 100.)
- `turn=T` is the page from turn T's first item on, so a jump is one request.
- `after=V` gives the items after version V, the answer's `version` or a host event's; `wait=S` waits up to 60 s for one. At most `Options.Waiters` requests (64 by default) wait at once; past that a request that would wait gets 503 with `Retry-After`. A waiter reads its page again only when one of its session's lists it asked for grew.
- An error is `{"error": ...}`, as web's: 400, 404, 405, 503 or 500.
- `q=TEXT` keeps items whose text holds TEXT, or a program whose output file, how it ended, or output's head or tail does, in any case, as Go's `strings.ToLower` folds it (trak's `Search`, which reads the file in large pieces newest first and parses only what holds the text; for a text with letters outside ASCII it looks for the longest ASCII run of 3 or more and checks each item found, and with less ASCII than that it reads every item of the lists). With `offset` and `limit` it counts every match: `total` is their number; `offset=-K` with K up to `limit` is read as `before=0` is, newest first, and goes on only to count. At most `Options.Searches` (4 by default) searches run at once; past that 503 with `Retry-After`. With `before=V` instead it gives the newest `limit` matches of items before version V (`before=0`: of all) and reads back only as far as it must to know them; `more` says older matches exist, `version` is then the first row's, the next `before=`, and `total` is the rows given, since it counts no further. A row is in the file's order either way.
- For the chat: `offset=-50&limit=50` costs about what `before=0` does, plus counting; to page older matches it should ask `q=TEXT&before=0&limit=50` (with its `lists=`), show the rows newest first as now, say "the newest 50" when `more` is true instead of a count of all, and offer older matches with `before=` the answer's `version`. Nothing else changes: the rows, ids, turns and kinds are the same.
- `text=KIND` answers instead with the command's own lines, as plain text, streamed: `last=`, `range=`, `grep=` and `full=1` are its flags. Nothing found is an empty answer. The cli's `show` reads it.

The chat widget reads these endpoints directly, so history has no JavaScript of its own. It is judged by these targets, on a 10,000-turn session in a large file, from a fresh process: the last 50 items in under 10 ms, any page of 100 in under 10 ms, and all of one kind, one line per item, in under a second. `history/timing_test.go` measures them, alone and among 49 other sessions, when run with `BITTLE_TIMING=1` on a quiet machine ([DECISIONS.md](DECISIONS.md)).

**tunnel** (c). It opens and keeps SSH tunnels to a host, lists them, checks their health and closes them, and brings one back when it drops. `ssh -L` forwards to a unix socket in a folder only this user can open, never to a TCP port. A proxied tunnel reverse-proxies a web UI or dashboard at the far end, websockets included, from its own origin.

- **Its own host name, not only its own port.** Cookies ignore ports, so each tunnel is served as `t-RANDOM.localhost` on its own loopback port. Its cookies are host-only, so neither the application's nor another tunnel's reach it.
- **A token.** An unguessable one, given once, in a link to its login path. That path sets the cookie and redirects to a clean URL, and no query string is ever logged or passed on.
- **Checks on every request.** The proxy checks the Host header on every request, and the exact Origin on websocket upgrades and anything but GET. It strips every cookie and header that is not the tunnel's own: cookies by the names the far end set (a nameless one too), request headers by an allowlist, and every header but `Link` of a 1xx answer. It sends `Referrer-Policy: no-referrer`.
- **A policy of its own on every answer.** `connect-src 'self'; frame-src 'self'; form-action 'self'; frame-ancestors 'self'` and `Options.Ancestors`, the application's origins: a tunnel's page reaches only its own origin by fetch, websocket, frame or form, so it is no launch point into the person's loopback, and only the application may frame it. A far end's own policy applies as well; a second policy only narrows.

An agent uses it as `bittle tunnel open|list|check|close`, and a person through its handler and widget. The agent lists, checks and closes only tunnels it opened, holds at most 8, and opens at most 4 at once, then one every 15 s (a token bucket; a close and an open again count). A tunnel the agent asks for waits until the person says yes in the widget, unless the application allowed it: a target alone allows only ports on that far end's own loopback, and any other remote must be allowed with its target as a pair, so the far end is not a hop into its network. A pending tunnel nobody allows goes after 10 minutes. The widget shows the target and remote from the module's own data, and its approve, login and close carry the tunnel's id, new for every open, with the target and remote shown; a tunnel replaced since is refused. SSH logins go through the askpass environment that the application passes in (`Options.Askpass`, and `Options.SSHFor` for each target's own ssh options), which is how it works with `secret` without importing it; `Options.Started` reports each ssh's pid, so the application can bind those tokens to it (`secret.Bind`); `sshwire.Wire.Tunnel` sets them. Its prompt names the commands with `{P}`, which the host fills with its prefix, so an application with another prefix tells the model its own command.

`<bittle-tunnels src="tunnel/">` (`tunnels.js`, `tunnels.css`, in `tunnel.Widgets`, served by `widgets.Handler` beside web's `client.js` and frame's `frame.js`) lists the tunnels with Show (in a `<bittle-frame>`), Tab and Close, has the open form, and puts the agent's requests in a block of their own after the person's. The agent can change the rows at will, so a click aimed at one button must not land on another: rows keep their place (the person's first, then the agent's, each in the order they came), Allow does nothing until its row has stayed put on the screen for a second, and it opens a dialog naming who asked, the name, the target and the remote, whose own Allow waits a second too. It talks only through `client.js`, writes text only and nothing inline, works by keyboard and has labels and roles. `examples/tunnel/browser.mjs` checks the isolation and the click in Chromium, Firefox and WebKit.

In Go: `tunnel.New(Options{SSH, SSHOptions, SSHFor, KnownHosts, Askpass, Allowed, Ancestors, Dir, Logf, Forward})` gives `*Tunnels`; `tunnel.Module(ts)` is the agent's word; `Handler` and `Widgets` the person's door; `Open`, `List`, `Approve`, `Login`, `Close` (each of the last three takes a `Ref`: id, target and remote), `Check`, `CloseAll` and `Origins`, which guard's `Frames` takes. `Forward` replaces ssh in tests.

**secret** (e). Lets a person type a password, a passphrase or a one-time code for SSH, built from the existing askpass code. ssh runs the host's own binary as its `SSH_ASKPASS`, with `SSH_ASKPASS_REQUIRE=force`. The binary asks the module over a unix socket, mode 0600 in a 0700 folder. It sends a one-time token that the module issued for that one ssh process, and the token is void after its first use. The application binds the token to the ssh process it started (`Bind(env, pid)`); on Linux a token answers only an askpass under that very process, so a program that reads it from `/proc` can't use it. In a chain each hop's ssh has its own token, and a token answers only for the ssh at its hop's place in the chain. The module shows the question in its widget, with the target it knows (user, host, port, which hop), and marks the prompt text as written by the remote side. The answer goes back on that socket only. The value never goes to:

- the model, trak, logs or events;
- error text, or ssh's captured stderr;
- a command line or the environment;
- disk.

Nothing is remembered: a reconnect asks again, which also avoids lockouts from replayed passwords. The agent learns only that the login worked or failed. Host keys are checked:

- ssh gets `-o StrictHostKeyChecking=ask`, a known-hosts file the application names, and the other host-key options pinned (no DNS, no global file, no known-hosts command, its own alias, no control master), so a user setting can't weaken them;
- ssh's own question about an unknown key, recognised by its exact form and only as a token's first, goes to the person, with its fingerprint;
- a changed key makes ssh fail. The module reads that failure, shows both fingerprints, and replaces the key in that file only when the person accepts. A reconnect that meets a changed key stops; it never prompts in a loop.

Nothing is accepted silently. [SECURITY.md](SECURITY.md) says what this does not protect against.

In Go: `secret.Main()`, first in `main`, is the askpass side. `secret.New(Options{Dir, Timeout, TokenLife, Logf, Events})` gives the `*Server`: `Env(Target)` gives one ssh its environment and a `done`, `Handler` and `Pending` the person's side, `AskReplaceKey` the changed-key question. `SSHOptions(knownHosts, Target)` pins the host-key options, `ChangedKey` reads ssh's failure, and `Target{User, Host, Port, Hop, Hops, Purpose}` is what the person sees.

**sshwire.** The wiring of `secret` into `shell`'s and `tunnel`'s ssh, which every application that has all three would write again: each ssh hop that runs here, and each tunnel's ssh, asks through `secret`, with `secret.SSHOptions` for its own target and the application's known-hosts file, and the tokens are bound to the ssh that was started with them. A hop's target is its `user@host` split at the first `@`, its port (22 when none), its place among the hops that run here (`shell.LocalSSH`) and the purpose the application gives; a tunnel's is its target, port 22, for "a tunnel". Each target also carries the known-hosts file (`Target.KnownHosts`), so an OpenSSH before 8.4 can have its host-key question checked. In Go: `w := sshwire.Wire{Secret, KnownHosts, Logf}`; `w.Shell(shell.Options{...}, purpose)` gives the options with `SSHEnv`, `SSHOptions` and `SSHStarted` set; `w.Tunnel(tunnel.Options{...})` with `KnownHosts`, `Askpass`, `SSHFor` and `Started`; `ShellTarget`, `TunnelTarget` and `Bind` are the parts. A package of its own, not methods on `secret.Server`, so `secret` still imports nothing (DECISIONS.md).

**frame** (d). A widget that shows a proxied page in a window inside the application. The page is untrusted. It comes from its tunnel's own origin, so `sandbox="allow-scripts allow-same-origin allow-forms"` is safe: the origin it keeps is the tunnel's, not the application's. It gets no top navigation and no popups that escape the sandbox. The application sends `frame-ancestors 'none'`, so a proxied page can't frame the application and trick clicks on approve or accept. Each tunnel's answers carry `frame-ancestors` with the application's origins only, so no other site can frame a tunnel. The widget holds no logic beyond a title, reload and close. Its Go package only embeds `frame.js` (`frame.Widgets`).

**approve.** Approval mode: a `Gate` that holds each job until a person approves it, edits it or rejects it, through its handler and widget. The decision is recorded in the session's `approvals` list. Its interface, in full:

```go
type Options struct {
	On      func(s *host.Session) bool // approval mode for s, asked for each job, off the loop; nil: Default
	Default bool
	Bash    func(s *host.Session) string // the bash that checks an edit with bash -n; "": none; nil: bash on PATH
}
type Pending struct{ Session, Prompt, Program int; Text string; Since int64; Checked bool } // Prompt names it; Since in ms
type Record struct{ Prompt, Program int; Proposed, Decision, Ran, Reason string; Time int64 } // an approvals item
type SyntaxError struct{ Bash string } // an edit bash -n refused, with bash's words; nothing ran
type Decision struct{ Decision, Text, Reason string } // approve, edit (Text runs) or reject (Reason is told)
const MaxReason = 4096
var Widgets embed.FS // approve.js and approve.css, for widgets.Handler

func New(o Options) *Approve
func (a *Approve) Module() host.Module // the approvals list; no command, no prompt
func (a *Approve) Gate(ctx context.Context, s *host.Session, program string) (string, bool, error) // host.Options.Gate
func (a *Approve) Handler(h *host.Host) http.Handler
func (a *Approve) Waiting(session int) (Pending, bool)
func (a *Approve) Decide(session, prompt int, d Decision) error
```

- **The two doors.** The person decides only through `Handler`, behind guard. The agent has no word, no prompt fragment and nothing in its environment that reaches a decision, and `Decide` is for the application's own code, never for a module's command.
- **What waits.** One job a session at most, named by `Prompt`, the prompt its reply answers (`host.Session.Held`), since the same text may be proposed again and a rejected job's number goes to the next one. A decision that names any other prompt, or a job no longer waiting, is refused, so a stale page never decides the next job.
- **An edit is syntax-checked.** Before an edit runs, `Options.Bash` reads it with `bash -O extglob -n` from stdin, with `BASH_ENV` and `ENV` emptied: bash parses it and runs none of it, nor any file. A syntax error (or a bash that can't check it within 10 s, after which it is killed, on unix with its process group) is refused as a `*SyntaxError` with bash's words, nothing is recorded and the job still waits, so the person fixes the edit. What a wrapper named as the bash leaves running is waited for a second at most. `bittle serve` checks with the runner's own bash (`shell.LocalBash` of the session's `bash` setting). For a run context with hops the bash is at the far end, so it checks nothing there and `Pending.Checked` is false; the widget then says under the edit that it is not checked. (Added 2026-12-24, as the old engine did.)
- **The record.** Each decision appends to `approvals` an item with `prompt`, `program` (the number it ran as, or would have), `proposed`, `decision` (`approve`, `edit`, `reject`), `ran` (an edit's text), `reason` and `time` (ms since 1970). If the append fails, nothing runs. An edit equal to the proposed text is an approval. Stop is no decision: nothing is recorded, the gate ends with its context, and the host tells the model the program was stopped while it waited. A rejection's reason is told to the model ("the user said no. REASON"); an edit runs as edited and the model is told what ran (section 3.2).
- **A restart.** What waits is kept in memory only. On Open the host asks the gate again for the job that waited, with the same `Held`, so the widget shows it again and an open page's decision still applies. An edit sent while the host restarts, before the gate is asked again, gets a 409 and stays in the widget, to be sent again once the job waits.
- **Watchdog and monitor programs are never held.** The gate sees only jobs. A watchdog program exists only while a job the person approved runs, its time is short and the kernel needs its answer (rule 3.3.3); holding it would leave the approved job unwatched, and a session in approval needs no look. A monitor program is the host's own. So approval mode is a check on each job the agent starts, not a sandbox: a model can still run commands in its watchdog programs while an approved job runs, and Stop ends both.

Its endpoints, under the mount (beside web's, as `api/approve/`):

| Endpoint | Answer |
|---|---|
| `GET ?session=N` | `{session, state, pending, decided}`: `pending` is `{session, prompt, program, text, since, checked}` or null, and `decided` the number of approvals. The host's state says `approval` a moment before the gate is asked, so in that state with nothing waiting yet it waits up to 2 s |
| `GET decisions?session=N&offset=O&limit=L` | a table page `{total, rows: [{id, cells}]}` of the session's approvals, the latest first; `id` is the item's place in the list, from 1, and `cells` a `Record`; `limit` is at most 200 |
| `POST decide?session=N` `{prompt, decision, text?, reason?}` | `{decision}`, as recorded; 409 for a prompt that does not wait, 422 for an edit with a syntax error, 400 for a bad decision, an empty edit or a reason past 4096 bytes, 404 for no such session |

A POST needs `X-Bittle: 1` (403 without) and a body of at most 1 MiB; an error is `{"error": ...}`. `<bittle-approve session="N" src="approve/">` reads `src` through `client.js`, under web's base, again on the session's `state` and `approvals` events and after a reset. It shows the program as text only, in monospace, scrollable and at most 40% of the window high (past 100,000 characters only Edit shows the rest), with Approve, Edit (a textarea: Ctrl+Enter runs it, Escape leaves it) and Reject with a reason (Enter rejects). Approve does nothing until the program and the button have stayed put on a visible page for a second (again after the widget is moved in the page), as tunnel's Allow, so a job that comes or moves under the pointer is not approved by a click aimed at the one before; Edit and Reject work at once, since the person's own text or a refusal is no theft. Each decision names the prompt of the job shown. A refused edit's error is shown and the edit stays. Below, folded, "Past decisions (N)" lists the latest 10 from `decisions`, each with its program, decision, time, reason and the first line of what ran or was proposed. The widget is hidden while nothing waits and nothing was decided. It is a labelled region, every control is reached with Tab, a new job is announced politely, and an edit under way is kept while the same job waits. It needs nothing inline; the page links `approve.css` after `bittle.css`.

**settings.** Typed, named values kept in trak, in three scopes:

- the defaults for new sessions;
- each session's own, over the defaults;
- the application's global ones.

A value of a session resolves as its own, else the defaults', else the declared default. The kinds are `string` (one line, at most 4096 bytes), `number` (within `Min` and `Max`, whole if `Integer`), `duration` (Go's form, such as `90s` or `1h30m`; bounds in seconds), `bool`, `enum` (one of `Choices`) and `context`, a run context: `local`, or hops joined by `>` as `shell.ParseContext` reads them (`ssh:me@box:22 > docker:dev > wsl:Ubuntu`). Each value is kept as its canonical text (`90s` becomes `1m30s`). A value is checked when it is set, and refused with a clear error if it is invalid, so `Spec` never meets one; the `model` setting is also checked by asking `Options.Model` for the name.

The application declares the settings it wants: `settings.BuiltIn(names...)`, which it may change (a default, bounds, help, but not kind or scope), and its own. The built-ins, with their defaults:

| Setting | Kind | Default | Goes to |
|---|---|---|---|
| `model` | string | `""`: the default connection, the first by name that does not need a login (`connections.Model("")`); an application may name one | `Options.Model(name)` |
| `run_context` | context | `local` | the runner's hops |
| `workdir` | string | `""`, the home directory | where programs start |
| `compact_at` | number, -1 or more | 100000 | `Limits.Context` (-1: never) |
| `max_tokens` | number, 0 or more | 0 | `Limits.MaxTokens` |
| `shown` | number, 100 to 10,000,000 | 8000 | `Limits.Shown` |
| `fails`, `same` | number | 5, 5 | `Limits.Fails`, `Limits.Same` |
| `watchdog`, `watchdog_min`, `watchdog_max`, `watchdog_program` | duration | 1m, 5s, 30m, 20s | `Limits.Watchdog`, `WatchdogMin`, `WatchdogMax`, `Program` |
| `silence`, `retry`, `grace` | duration | 2m, 10s, 5s | `Limits.Silence`, `Retry`, `Grace` |
| `kill`, `start` | duration | 10s, 3m | `Limits.Kill`, `Limits.Start` |
| `bash`, `ssh`, `docker`, `wsl` | string, global | `""`: found by name | `shell.Programs` |

A built-in that is not declared keeps the host's default.

```go
type Kind string // String, Number, Duration, Bool, Enum, Context
type Setting struct {
	Name, Label string
	Kind        Kind
	Default     string // its text form; must be valid
	Global      bool   // one value for the application; else a default each session may override
	Min, Max    float64 // Number, Duration in seconds; Max 0: no bound
	Integer     bool
	Choices     []string
	Help        string
}
type Options struct {
	Settings []Setting
	Model    func(name string) (host.Model, error)                         // such as (*connections.Connections).Model; quick: it runs on the loop
	Runner   func(RunContext) func(host.RunnerConfig) (host.Runner, error) // nil: Shell; it only builds, on the loop
}
type RunContext struct {
	Session  int
	Hops     []shell.Hop
	Workdir  string
	Programs shell.Programs
}
type Values map[string]string // by name, resolved; Number, Duration, Bool, Hops read them

func BuiltIn(names ...string) []Setting
func Shell(c RunContext) func(host.RunnerConfig) (host.Runner, error) // shell.Runner, with .bittle/sN as the session's folder
func Format(hops []shell.Hop) string                                 // a run context's text
func Open(o Options, ho host.Options) (*Settings, *host.Host, error) // reads the values, then host.Open with Spec and the module added
func (s *Settings) Spec(sess *host.Session) (host.Spec, error)
func (s *Settings) Values(session int) Values // 0: a new session's
func (s *Settings) Set(scope string, session int, name, value string) error // scope: global, defaults, session
func (s *Settings) Reset(scope string, session int, name string) error
func (s *Settings) Start(name string, values map[string]string) (*host.Session, error)
func (s *Settings) Page(scope string, session int) (Page, error)
func (s *Settings) Handler() http.Handler
var Widgets embed.FS // settings.js, new-session.js, settings.css
```

- **The record.** One root list, `settings`, of changes `{scope, session, name, value, reset}`; the latest wins. It is written through `Host.Append`, since the defaults and the global values belong to no session and a broken session's own value must be fixable; each change is a host event, `root.settings`, which web's event stream passes on. Each change reaches memory through `Host.AppendThen`, before its event. A `Start`'s own values are recorded by the new session's first `Spec`, on the loop, in the group of the host's `Start` that records the session itself, so a crash keeps the session with its values, `run_context` among them, or neither. `Open` reads it before it opens the host, since the host asks `Spec` of every session as it opens, and keeps every value in memory from then on. A value the record holds that is no longer valid, or of a setting no longer declared, is left out with a log line.
- **Spec** reads memory only: no I/O, and no `Append` but that of a new session's own values. It asks `Options.Model` for the `model` setting's connection and `Options.Runner` for a runner from the run context, `workdir` and the programs, and turns the rest into `Limits`.
- **A change** reconfigures the sessions it reaches: a session's own value that session, a default every session that has none of its own, a global value every session. `Reconfigure` applies it as section 3.2 says: before the next prompt, the kernel's times after that step, the runner at the next job. A session whose `Spec` failed at load, such as for a model connection that is gone, is `broken`; a change that reaches it tries again and resumes it.
- **Start** checks every value first, starts the session through `host.Start` and gives its first `Spec` the values, keeping as its own those that differ from the defaults.
- `Set`, `Reset` and `Start` must not be called from a host hook.

`Handler()` is mounted behind guard with `http.StripPrefix`, as `settings/` under web's mount, so the widgets reach both through `client.js`:

| Endpoint | Answer |
|---|---|
| `GET values?scope=global\|defaults\|session&session=N` | `{scope, session, settings: [{name, label, kind, default, global, min, max, integer?, choices?, help?, value, own, base}]}`: `value` as it resolves in the scope, `own` if the scope sets it, `base` what it would be without: the defaults' value, or the declared default |
| `POST set` `{scope, session?, name, value}` | that scope's page; 400 with the reason for a refused value |
| `POST reset` `{scope, session?, name}` | that scope's page |
| `POST start` `{name, values?}` | 201 and `{n, name}` |

Every POST needs `X-Bittle: 1` and a body of at most 1 MiB; an error is `{"error": ...}`.

The widgets, served by `widgets.Handler(web.Widgets, settings.Widgets)`, need nothing inline and write only text; a page links `settings.css`, their look, after `bittle.css`, and needs no CSS of its own for them. Both follow web's event stream: on `root.settings` or a reset they read again, so a change from another tab or client shows at once; an input with the focus keeps what is typed in it, and the form follows the defaults only until it is touched. `<bittle-settings scope="defaults|global|session" session="N">` is the editor: an input per kind (a checkbox, a select, the hops of a run context, a text input), each labelled and described by its help and its error; a value is sent when it is changed, a refused one keeps its text and is marked `aria-invalid` with the server's reason, and Reset takes the scope's own value away. `<bittle-new-session fields="model workdir">` is the form: name, folder, run context as hops (SSH with a port, container, WSL), and the settings it names, filled in from the defaults. It starts the session through `POST start`, then sets the folder through web's `POST sessions/N/move`, and fires `started`. The folder is web's `web_folder`, the sessions list's folder; settings writes no list of web's.

**connections.** Named model connections, each with a state: `ready`, `needs login` or `failing`, with the last error. It also holds the login methods, which turn what a person types into the headers the HTTP adapter sends. Sophie's header, password and token methods moved here (principle 3). A credential is held in memory only: it never goes to trak, a log, an error, an event, a URL or a program's environment, and after a restart a connection that needs one is `needs login`. A definition is kept in trak, in the root list `connections` (type `connections_def`; the last item of a name wins, `removed` deletes), and holds no secret: name, URL, model, method, the method's header name, variable, file or token URL and scope, and `plain_http`. A URL with a login, a query or a fragment is refused, and `Load` skips, with a log line that names no value, any item of the record that `Put` would refuse. The module declares its list through `Module.Root` and records each change through `Host.AppendThen` (a rename is the `removed` item and the new one in one group), so each is a host event, `root.connections`, and memory has the change before the event is told.

| Method | The person types | What is sent |
|---|---|---|
| `none` | nothing | nothing |
| `bearer` | `key` | `Authorization: Bearer KEY` |
| `header` | `key` | the definition's header, with KEY |
| `basic` | `user`, `password` | `Authorization: Basic` |
| `token` | `id`, `secret`, and `user`, `password` if the endpoint wants them | a standard OAuth 2.0 token request to the definition's token URL (client credentials, or the password grant), then `Authorization: Bearer TOKEN` until it expires |
| `env`, `file` | nothing | `HTTPOptions.KeyEnv` or `KeyFile`: backend reads the key at each request |

```go
func New(o Options) *Connections // Options{Client *http.Client; Changed func(Connection); Logf func(string, ...any)}
func (c *Connections) Module() host.Module      // for host.Options.Modules; no commands
func (c *Connections) Attach(h *host.Host) error // after host.Open: reads the record, then writes through h.Append
func (c *Connections) Load(w *trak.Writer) error // deprecated: Attach; its changes have no host events
func (c *Connections) Model(name string) (host.Model, error) // "": the default connection
func (c *Connections) Default() string                      // the name Model("") would ask now
func (c *Connections) List() []Connection
func (c *Connections) Get(name string) (Connection, error)
func (c *Connections) Put(old string, d Def) (Connection, error) // old "": add; else edit, a rename too
func (c *Connections) Delete(name string) error
func (c *Connections) Login(ctx context.Context, name string, typed map[string]string) (Connection, error)
func (c *Connections) Logout(name string) (Connection, error)
func (c *Connections) Check(ctx context.Context, name string) (Connection, error) // a tiny request
func (c *Connections) Handler() http.Handler
func Fields(method string) []Field // what a method's login asks for
var Methods []string
var Widgets embed.FS // connections.js
type Def struct {
	Name, URL, Model, Method, Header, Env, File, Token, Scope string
	PlainHTTP bool // a login may go over http:// to a host that is not loopback
}
type Connection struct {
	Def
	State   string // Ready, NeedsLogin, Failing; Deleted only to Changed
	Error   string // the last error, with no piece of a credential
	Expires int64  // ms since 1970: when a held token ends; 0: not known
}
```

`Model(name)` is what `settings` or the application puts in a `Spec`. It reads the connection again at each request, so an edit or a login counts at once, and builds `backend.NewHTTP` with `Headers` from the held login. Before `Attach` it takes any name, since the host asks `Spec` for the sessions it resumes while it opens; after it, an unknown name is an error. The name `""` is the default connection, looked up at each request: the first by name that does not need a login (`ready` or `failing`: one failed request never moves default sessions to another connection), else the first by name, so one added or logged in later counts; it is taken with no connection too, and a request then fails with "no model connection: add one". `Default()` names it. State follows each request: a `LoginError` turns the connection to `needs login` and forgets the login it used; a `QuotaError`, a network failure or any other error to `failing`; a success to `ready`. Every error it returns, which the host records, has each piece of 4 bytes or more of every secret it knows taken out, in any case and in each form an endpoint may echo it in (plain, URL-encoded, JSON-escaped, base64), since an endpoint may echo a key or its end. A reply, streamed parts too, that holds a piece of 8 bytes of a secret is refused with an error, never passed on or altered. An edit that changes the URL, the method, the header, the token URL or `plain_http` forgets the login, so a key never goes to a new endpoint. A login is set only on the definition it was made for: an edit, a delete or a logout while it is under way drops it, and a login body's `url`, which the widget sends, must be the URL now. A typed secret is at least 8 characters, and a login over plain `http://` to a host that is not loopback needs `plain_http`. A redirect to another scheme, host or port is never followed, whatever the application's `Client`. Its endpoints, under the mount, behind `guard`:

| Endpoint | Answer |
|---|---|
| `GET connections?offset=&limit=&q=` | a table page `{total, columns, rows: [{id, cells}], methods}`, by name; `cells` is a `Connection`; `methods` the typed fields of each method |
| `GET connections/NAME` | the `Connection` |
| `POST connections` `{name, url, model, method, header?, env?, file?, token?, scope?}` | 201 and the `Connection` |
| `POST connections/NAME` (a definition) | the `Connection`; a new name renames |
| `POST connections/NAME/delete` | `{deleted: true}` |
| `POST connections/NAME/login` `{key}`, `{user, password}` or `{id, secret, user?, password?}`, each with `url?` | the `Connection`; nothing typed is answered back; refused if `url` is not the connection's URL |
| `POST connections/NAME/logout` | the `Connection` |
| `POST connections/NAME/check` | the `Connection` after a tiny request |

Every POST needs `X-Bittle: 1` and a body of at most 64 KiB; an error is `{"error": ...}`. A login comes only in a POST body. `<bittle-connections path="connections">`, served by `widgets.Handler(web.Widgets, connections.Widgets)`, lists the connections with their states and last errors, and has the add and edit form and each method's login form, which shows the URL and sends it: password boxes, `autocomplete=new-password` (password managers ignore `off` there), cleared at the send, all by keyboard, with labels, `textContent` only and nothing inline. It follows web's event stream, so the page mounts web too: it reads the list again on `root.connections`, a reset, a session's `state` (a failed request may change a connection's state), and when the page is seen again, since a login is held in memory and has no event. It never polls.

**web.** The HTTP face of a host:

- the sessions list as table pages, with each session's name, state, folder and hidden flag, kept in its own lists;
- start, send, stop, rename, hide and move;
- the event stream, from `Host.Subscribe`;
- a program's output, live while it runs and in ranges after;
- `client.js`, `bittle.css`, the status widget and the sessions widget.

`web.Module()` goes in `host.Options.Modules`: it adds the lists `web_name`, `web_folder` and `web_hidden` to each session. `web.New(h, web.Options{Open, Remote, Beat})` is an `http.Handler`, mounted anywhere with `http.StripPrefix`; `web.Widgets` holds `client.js`, `status.js` and `sessions.js`, served beside `widgets/`. `Remote(s)`, if given, says a session's programs run at the far end of a run context: web then opens none of its output files. The default `Open` goes to an output file one name at a time below the working folder, through no link (SECURITY.md, web). (Added 2026-12-24: `Options.Remote`, and `sessions.js`.) A new session's `Spec` comes from `host.Options.Spec`, which `settings` supplies, so web needs none. Its endpoints, under the mount:

| Endpoint | Answer |
|---|---|
| `GET sessions?offset=&limit=&sort=&q=&hidden=1&folder=F` | a table page; columns `n`, `name`, `state`, `folder`, `since`, `hidden`; hidden sessions only with `hidden=1`; `folder` takes F and the folders in it; `limit` at most 500 |
| `GET sessions/N` | `{id, n, name, state, since, folder, hidden, error?, program?, doing?}`: `since` is when the state changed, `program` the job that runs (not a watchdog or monitor program) and `doing` its first line |
| `POST sessions` `{name, folder?, text?}` | 201 and the session; `text` is its first message |
| `POST sessions/N/send` `{text}` | the session; 400 for an empty message or a broken session |
| `POST sessions/N/stop` | the session |
| `POST sessions/N/rename` `{name}`, `move` `{folder}`, `hide` `{hidden}` | the session |
| `GET sessions/N/programs/P/output?offset=&limit=` | at most `limit` bytes (default 1 MiB, at most 4 MiB) from `offset`, with `X-Bittle-Offset` and `X-Bittle-Running`. Running: what the file has, then live output, until the end, `limit`, or 5 minutes. Ended: a range of the file, with `X-Bittle-Size`, the size its recorded end gives; the answer is streamed, without `Content-Length` |
| `GET events` | the event stream (SSE): `hello {resumed, beat, version}`, then each host event but `output` as `{session, kind, path?, text?, program?, prompt?, version}` (an item of a root list: `session` 0, `kind` `root.LIST`) with the id `epoch-seq-version`, and a `beat` event every 15 s |

Every POST needs `X-Bittle: 1`, a header a form can't send, and a body of at most 1 MiB; an error is `{"error": ...}`. The stream resumes after `Last-Event-ID` from the last 4096 events; a stream that can't (a restart, or the host cut web off) opens with `resumed: false` and the `version` its Last-Event-ID held (0 without one), and the client reads again what it shows, or history's items `after=` that version; client.js tells it as `{kind: "reset", version}`. A stream that falls 1024 events behind, or whose host subscription got `lost`, ends, and the client comes back. `client.js` exports `setBase`, `url`, `request`, `get`, `post`, `subscribe` and `connection`, and is every table's `BittleTable.request`. `<bittle-status session="N">` shows a session's state, the program that runs, and for how long. `<bittle-sessions label="Sessions" search>` is the sessions list: a `<bittle-table>` on `GET sessions` with a "Show hidden" switch, and for the picked session Rename, Move (to a folder), Hide or Unhide, and Stop; it follows the event stream, so another client's rename shows; picking a row (click or Enter) fires `select` with `{n}`; a name or folder the person typed and has not sent survives live updates and their other actions, an answer older than one shown is dropped, and the focus goes to the legend when a button it is on turns off; property `selected` (a number) picks one without the event, `refresh()` reads again. Keyboard throughout, a labelled region, the actions a `fieldset` with a legend, errors in a `role=alert`, text only and nothing inline. To adopt it, a page imports `/widgets/sessions.js` in place of `table.js`, puts `<bittle-sessions id="sessions">` where its `<bittle-table src=".../sessions">` was, listens for `select` and reads `e.detail.n` (not `e.detail.row.cells.n`), sets `selected = n` where it set the table's, and drops its own subscribe-and-refresh of the table and its rename, move, hide and stop controls; `examples/web` does so. Web decides nothing about who may reach it: the application mounts it behind `guard`, and its pages need nothing inline.

**guard.** Who may reach an application's HTTP: a token always, on loopback too, since the agent's own programs can reach loopback. The person gets in through a one-time login link the application prints, which sets the token as a cookie. The cli sends the token as a bearer token, read from a token file only this user can read, and can ask for a new login link. The token may be kept across restarts in that file. It also refuses cross-site and same-site requests, and checks the Host and the exact Origin against DNS rebinding. It sends the whole set of security headers, CSP included, with `frame-ancestors 'none'`. Its `frame-src` lists the origins of a function the application passes in, usually `tunnel`'s list, so an application never writes an origin itself and guard needs no import. Sophie's guard moved here (principle 3). In Go: `guard.New(Options{Token, File, Addr, Frames, CSP})`, then `Wrap(handler)`; `URL()` is a fresh login link; `TokenFile` writes the token file; `LoginPath`, `LinkPath` and `LinkLife` (24 hours) are its paths and a link's life; `ReadTokenFile` is the cli's side.

**cli.** The `bittle` command line as a client of a running `web`. Sophie uses it for its own command line. It finds the server's address and token in guard's token file (`guard.ReadTokenFile`, which refuses a file or folder others can read or change, and a link), and sends every request with `Authorization: Bearer` and `X-Bittle: 1`, through no proxy. `cli.Run(ctx, cli.Options{File, Base, Name, Client}, args, stdin, stdout, stderr) int`; `Base` is web's mount, `/api/` by default, with history's handler at `Base + "history"`. The commands:

| Command | Does |
|---|---|
| `list [--all]` | the sessions, one a line: number, state, name, folder; `--all` hidden ones too |
| `start NAME [TEXT]` | a new session, TEXT its first message; prints its number |
| `send N TEXT` | a message to session N; the words are joined by spaces |
| `show N [--kind KIND] [--last K] [--grep TEXT] [--full]` | history's lines, as the agent's `history KIND` prints them (KIND as there; `all` by default); nothing found exits 1, as grep |
| `follow N` | the person's and the agent's messages (history's `inbox` and `agent`) in the same one-line form, as they come, until interrupted |
| `stop N` | stops what session N does |
| `link` | a new one-time login link, from guard's `LinkPath`: how a person gets into the page from a terminal |

TEXT `-` is standard input, less its last newline. Exit codes: 0 done, 1 not found, refused or no server, 2 a usage mistake. A refusal prints the server's own words and its status.

**table** (f). The standard table: sortable, scrollable, responsive and virtualised, with the same look everywhere. The page holds a bounded number of rows. It reads pages from any endpoint on the page's own origin (it refuses another, so its token stays there) that answers `GET src?offset=O&limit=L&sort=S&q=Q` with this JSON:

```
{"total": N,
 "columns": [{"name": "turns", "label": "Turns", "kind": "num", "sortable": true, "priority": 3}],
 "rows": [{"id": "s1", "cells": {"turns": 12}}]}
```

- `total` is the number of rows the query has; `rows` holds at most `L` of them, from `O` on, each with an `id` (what `select` reports) and its `cells` by column name. A page short of what `total` promises means the rows changed under the table, which reads the screen again once.
- `columns` may be left out when the page gives the element its columns (its `columns` property, or attribute as JSON); the element's win. In a column only `name` is needed: `kind` is `text` (the default), `num`, `time` or `state`.
- `S` is a column's name, or `-name` for the other way round; `q` is the search box's text. Both are left out when empty.

A page that fails or does not answer in time is tried again, later each time, and a page that leaves the screen is no longer waited for.

**chat** (g). The chat view and the compose box, in `widgets` (`chat.js`, `chat.css`, `compose.js`), since they have no Go side of their own: they read history's and web's endpoints through `client.js`. (Changed 2026-12-24 as built: the elements, their attributes and events, and a budget for each.)

- `<bittle-chat session="N" src="...">` shows session N's conversation. `src` is history's endpoint, by default `history` under web's base. Its rows are the items of history's lists `inbox`, `agent`, `programs` and `replies`, in the record's order: the person's messages, the agent's (messaging's list, or without it the scripts themselves), a reply that did not run, and a compaction as a marker. A turn's scripts fold under its first message: a click shows the script, its output's head and tail, the watchdog looks at it (asked for when it opens, wherever they are among the other rows), and its full output from web's output endpoint, live while it runs. Replies that ran and watchdog programs take no room of their own.
- It is virtualised: only the rows near the screen are elements, each as tall as it is, measured once shown; the row at the top of the screen keeps its place when a height above it changes, and the spacer is squeezed past 8,000,000 px as the table's is. Under the squeeze a scroll of less than a screen (a wheel, a key) moves the rows by its own pixels, and the scrollbar is put back where that place maps to once scrolling rests; a longer one (a drag, Home, End) and the scrollbar's ends go where the scrollbar maps to. A page is fetched once scrolling rests.
- It follows the session through web's event stream: an event of one of its lists reads history's `after=` the last row's version it holds, so a reconnect or a restart loses and repeats nothing; a program's end reads that row's page again. At the bottom it stays there; above, a button counts the new messages.
- With `notify`, a "Notify me" button asks for leave to notify (a browser asks only on a click), and the session going idle while the page is hidden is a notification; where the constructor is missing (Android's Chrome), the page's service worker shows it, if it has one. (Added 2026-12-24.)
- The bar has a turn box (`find(turn)`, one `turn=` request; a turn that shows nothing of its own, a watchdog's, lands on the next row shown), a search box (`q=` with `before=0`, the newest 50 matches; a click is `reveal(row)`), Latest (`end()`), where the screen is, and errors. It fires no events.
- `<bittle-compose session="N">` posts through web's `sessions/N/send`. Enter sends, Shift+Enter starts a new line. The draft is kept per session for the tab, and a failed send keeps it and says why. Sending waits while the event stream is not connected or the session is broken, and the box says why; a Stop button shows while the session works. It fires `sent` with `{session, text}`.
- Both work under guard's CSP (no inline script or style: CSSOM only), are reachable by the keyboard, and have roles: the chat is a `feed` of `article`s with their place.

It is judged by these measures, at 10,000 and at 200,000 turns in headless Chromium on this machine (`examples/chat/browser.mjs`): it opens showing the latest within 1 s; scrolling back keeps frames under 20 ms median and 50 ms at the 99th percentile; a jump anywhere, by the scrollbar (set or dragged), the turn box or a search result, shows its rows within 100 ms; and the row elements stay bounded.

**term.** The minimal terminal harness, an application built from `host`, `shell` and `backend`, with `messaging` if asked. It reads lines, sends them as messages, prints the stream, and switches between sessions. It is mainly for trying real models. `term.Run(ctx, term.Options{In, Out, Host, File, Model, Dir, Messaging, Limits})` reads lines until `:quit`, the end of the input or ctx's end. Without a `Host` it opens one on `File`, every session asking `Model`, with programs on this machine starting in `Dir` and their files in `Dir/.bittle/<file's name>-N`; with one, it drives that host and leaves it open. Of the current session it prints each reply as it streams (`[reply]`), each program's output (`[program N]`) and end, the notes for the person (`[note]`) and for the model (`[to the model]`), `done`'s TEXT, the agent's messages (`agent: TEXT`, with messaging), and each state, a broken one with its error; of another session only that it went idle or broke. A line that does not start with `:` is a message to the current session. The commands, as `term.Help` says:

| Command | Effect |
|---|---|
| `:new NAME` | start a session and switch to it |
| `:ls` | the sessions, their states, and `*` at the current one |
| `:go N` | switch to session N |
| `:stop` | stop what the current session runs (`Session.Stop`) |
| `:quit` | leave; so does the end of the input, once every session is idle, so a pipe works |
| `::TEXT` | send `:TEXT` |

`bittle term` runs it with the flags `-url` (an OpenAI-style endpoint, `http://127.0.0.1:11434/v1` by default), `-model`, `-reasoning` (sent as `reasoning_effort`), `-key-env` or `-key-file` (never a key on the command line), `-file` (`.bittle/term.trak`), `-dir`, `-messaging` (on by default), `-max-tokens` and `-context`. Ctrl-C leaves, as `:quit` does; the host's close ends what still runs.

The `bittle` command, in `cmd/bittle`, is an application like Sophie. `bittle term` runs `term`. `bittle serve` runs `web`, `guard`, `messaging`, `history`, `settings`, `connections`, `approve`, `secret`, `tunnel`, `frame`, `table` and `chat`. `bittle askpass` is `secret`'s helper. `bittle [-data FILE] COMMAND` is the cli, against the server of that record.

- **Flags.** `-data FILE`, the record (default `bittle/bittle.trak` in the user's config folder; the token file is `FILE.token` and ssh's known hosts `known_hosts` beside it); `-addr HOST:PORT`, loopback `127.0.0.1:7717` by default, port 0 a free one; no token flag, since a command line is seen by every local user: guard keeps its token in the token file, or makes one. No model key ever comes on the command line: a model is a connection, made and logged in to in the page. It prints a login link.
- **Wiring.** `settings` with every built-in, `model` defaulting to the connection `main`, and one setting of its own, `approve` (bool, off), which is approve's `On`. Its runner is shell's, whose SSH hops ask through `secret` with `secret.SSHOptions` and their own known-hosts file; a tunnel's ssh asks the same way, with the same file. Both are `sshwire`'s. The agent has `bittle tunnel` through tunnel's module; guard's `frame-src` is the tunnels' origins, and the page's own origins are tunnel's `Ancestors`. web's output endpoint refuses a session with a remote run context, since the file is at the far end. Under `/api/`: web, `history`, `settings/`, `connections`, `approve/`, `secret/`, `tunnel/`; under `/widgets/`, the widgets; the rest is the page.
- **The page** (`cmd/bittle/page`, embedded): `index.html`, `app.js` and `page.css`, nothing inline. Secret's questions above everything, since a tunnel's login comes without a session; the new-session form and the sessions table; the picked session's status, approve, chat and compose box; the connections, the tunnels, the session's own settings, the defaults and the global settings. It only places the widgets and passes the picked session to them.

## 5. Tests

Few, quick, and aimed at real risk. The owner prefers reasoning through the code, and reviews by fresh readers, to long contrived tests. `go test ./...` runs every Go test below, in about half a minute on a 32-core machine; the `browser.mjs` files need node, playwright and a browser, and run apart. What they showed on 2026-12-24 is in [STATUS.md](STATUS.md).

| What | Where |
|---|---|
| The kernel's exhaustive state check, and `Machine` | `kernel/explore_test.go`, `kernel/machine_test.go` |
| The host: the loop, watchdog turns, the gate, the guards, compaction, Reconfigure, broken sessions, subscribers, resume after a crash at every record group (`TestCrashWindows`), and the rules the minimal harness's tests proved (DECISIONS.md, term) | `host/host_test.go`, `jobs_test.go`, `rules_test.go`; `load_test.go` counts what Open reads |
| shell: runs, kills, commands, the output and disk limits, a crash, throughput, Close, and real ssh logins of one and two hops where sshd can run | `shell/shell_test.go` |
| backend: the HTTP adapter's streams, silence, cancel, errors and limits, the key file, the fake | `backend/http_test.go`, `fake_test.go` |
| messaging: the parser, its problems, the messages through host, and bash as the oracle (a seeded test and `FuzzParse`) | `messaging/*_test.go` |
| history: kinds, outputs, pages, streaming, live waits, the review's probes; the 10,000-turn timings with `BITTLE_TIMING=1` | `history/*_test.go`, `history/timing_test.go` |
| secret leakage: a known secret through a fake ssh and a real ssh login (a user-level sshd, a passphrase, an unknown and a changed host key), then the logs, the events, the environment, ssh's stderr, sshd's log and the test's folders searched for it; tokens, hops, question kinds | `secret/secret_test.go`, `sshd_test.go` |
| connection leakage: a known key through the page's login, echoed by the endpoint in every encoded form and inside replies, refused, logged out; the record, every file of the folder, the logs, the events, every HTTP answer and the environment searched for every 4 bytes of it; each attack of its review | `examples/connections/main_test.go`, `connections/*_test.go` |
| tunnel: the proxy, pending requests, ids, `Allowed`, the agent's limits and rate, retries, headers and 1xx, the handler | `tunnel/tunnel_test.go` |
| guard, approve, settings, web, cli, term, widgets, and `bittle`'s flags and page | each package's `*_test.go`; `cmd/bittle/*_test.go` |
| Each example host with a page: nothing inline, and its model | `examples/*/main_test.go` (approve, chat, connections, messaging, settings, table, web) |
| The table at 10,000 and 1,000,000 rows: a drag down the scrollbar, jumps past the squeeze to 1%, 50%, 99.9% and the end, follow mode over a hung endpoint, retries, the keys and aria | `examples/table/browser.mjs` |
| The chat at 10,000 and 200,000 turns (`TURNS=200000`, past the squeeze), timed against the targets in section 4: jumps by the scrollbar and a drag of its thumb, every turn reachable, a dropped stream resumed, the idle notification | `examples/chat/browser.mjs` |
| web, approve, settings and connections in the page | `examples/web`, `approve`, `settings`, `connections`: `browser.mjs` |
| The tunnel's isolation: a proxied page, framed and in a tab, tries to reach the application, its cookies, another tunnel and the person's own loopback servers, another site tries to frame it, and the agent tries to move a pending request under the person's click, in Chromium, Firefox and WebKit | `examples/tunnel/browser.mjs` |
| `bittle serve` from the login link to an answer in the chat, with the cli against it | `cmd/bittle/browser.mjs` |

The scenario rig and its scenarios were deleted with the engine (section 6). What they checked is the host's, and the host has these tests.

## 6. Deleted, and lines before and after

The old engine and the minimal harness were deleted on 2026-12-24 (`511b21f` and the commits before it). This table was the plan; the last column is what came of it.

| Before | Lines | Planned | Actual, 2026-12-24 |
|---|---|---|---|
| kernel/kernel.go, machine.go | 417 | kernel: 417, unchanged | kernel.go unchanged; machine.go 166 (comments changed) |
| kernel/ minimal harness: harness, session, runtime, store, model, terminal; cmd/bittle-min | 1,950 | the host, built from its design, and `term` | deleted; `term` 264, `bittle term`'s flags in `cmd/bittle` |
| engine loop: drive, loop, execute, session, compact, prompts | 2,139 | host | deleted; `host` 1,872 |
| engine.go, schema.go, commands.go | 1,628 | host, web, cli | deleted; `web` 710, `cli` 322 |
| backends.go | 423 | connections | deleted; `connections` 920 |
| ask.go | 249 | secret | deleted; `secret` 591 |
| settings.go | 249 | settings | deleted; `settings` 584 |
| view.go, index.go, timeline.go, search.go | 1,079 | history and web's sessions page; the rest deleted | deleted; `history` 1,012 |
| task.go | 229 | deleted | deleted |
| backend/ | 926 | backend 800; replay.go deleted | `backend` 507 |
| internal/shell | 545 | shell 650 | deleted; `shell` 724 |
| internal/store, clock | 183 | deleted: trak's structs and bool, and the host's clock | deleted |
| web/, cli/, cmd/ | 590 | web, cli, the `bittle` command | deleted (`legacy/web`, `legacy/cli` with them); `cmd/bittle` 314 |
| rig/ (scenario, generate) | 572 | deleted | deleted |
| new: messaging, tunnel, guard, approve, frame, widgets | | | 462, 881, 296, 276, 3, 28 |
| **Go total** | **11,167** | **about 7,600**, with five new modules | **10,269** (12,406 with blank and comment lines); 9,913 without the kernel |
| JS and CSS | 2,532 | about 2,600, with three new widgets | **2,790** (3,355 with blank and comment lines) |

The Go total is a third over the plan. Every module past its budget says why in [DECISIONS.md](DECISIONS.md); most of the overrun came from the hostile reviews' fixes. Tests (9,388 lines) and the example hosts (1,047) are not counted.

The counts below are Go lines without tests, blank lines and `//` lines, and JavaScript and CSS lines without blank and comment lines, each with the lines with them beside. [DECISIONS.md](DECISIONS.md), "Line counts", has the command that makes them.

| Module | Go | with blank and comment lines | JS and CSS | with blank and comment lines |
|---|---:|---:|---:|---:|
| kernel | 356 | 419 | | |
| host | 1,958 | 2,398 | | |
| shell | 724 | 863 | | |
| backend | 507 | 621 | | |
| messaging | 462 | 565 | | |
| history | 1,012 | 1,191 | | |
| tunnel | 881 | 1,080 | 278 | 329 |
| secret | 591 | 733 | 97 | 114 |
| frame | 3 | 10 | 52 | 74 |
| approve | 276 | 359 | 180 | 210 |
| settings | 584 | 693 | 327 | 391 |
| connections | 968 | 1,185 | 177 | 213 |
| web | 710 | 853 | 226 | 297 |
| guard | 296 | 373 | | |
| cli | 322 | 370 | | |
| term | 264 | 304 | | |
| widgets (table, chat, compose, bittle.css) | 28 | 41 | 1,428 | 1,706 |
| cmd/bittle (serve, term's flags, the cli's entry, the page) | 314 | 365 | 79 | 86 |
| **total** | **10,269** | **12,406** | **2,790** | **3,355** |

shell's `runner.sh` is 256 lines without blank and comment lines (315 in all), against 330. Some figures in DECISIONS.md were counted other ways (with comment lines, or before later fixes); this table is the one to compare.

**Deleted, and why:**

- **The second host.** The engine and the minimal harness each ran the kernel their own way. Now one host does.
- **Tasks and audits** (`task.go`, the Tasks views). No application uses them, and an audit is a second session that an application can start itself.
- **Parent and child sessions, and notifying another session.** Sophie's notify-when-idle needs only the idle event. The session tree becomes the sessions table, with folders as a column and a filter.
- **The time-travel bar** (`warp.js`, `Moment`, the `v` parameter on every endpoint). trak's own viewer does this better.
- **The timing strip** (`timing.js`, `timeline.go`) and **the session tree** (`tree.js`). The table, the chat and the status widget replace them.
- **`panels.js`.** Its ask panel moves to `secret` and its approval panel to `approve`.
- **The index cache.** trak reads one session's pages directly now.
- **The replay backend, the pace setting, the scenario rig and the generator.**
- **The session document compaction.** The kernel's notes replace it.
- **The start call in the core.** It is part of messaging now.
- **Remembered SSH passwords.**
- **`internal/store` and `clock`.**
- **`cmd/bittle-min`.** It is `bittle term` now.
- **The engine's packages:** the top-level library, `legacy/web` and `legacy/cli` (where the old `web` and `cli` had moved), `rig`, `scenarios`, `clock`, `internal`, and backend's engine kinds. Sophie uses the modules instead.

A feature brought back needs a module here first.

## 7. Security stance

- Everything listens on loopback. The person's door always needs `guard`'s token.
- Each tunnel has its own host name, port and token, and forwards over a private unix socket.
- A secret goes from the person's keyboard to the waiting ssh process and nowhere else.
- `secret`, `frame` and `tunnel` each get a hostile review by a fresh reader. Done, with guard, host, shell, backend, table, web, messaging, history and connections as well; [STATUS.md](STATUS.md) lists what each found.

[SECURITY.md](SECURITY.md) says what they do not protect against, at least:

- **A process of the same user.** That includes the agent's own programs on a local run context. Such a process can read memory, ptrace ssh, read the browser's storage, or wait for the person to type into a prompt it caused.
- **Prompt text from the remote side.** A hostile sshd can ask for anything. The widget shows the real target, but the person still decides.
- **The person typing a secret into the chat** or into a proxied page instead of the widget.
- **Swap and core dumps,** which can hold a secret that passed through memory.
- **Other local users** reaching a loopback port. Each is still guarded by a token.
- **A browser that doesn't resolve `*.localhost` to loopback,** where a tunnel's origin falls back to a port only, with weaker isolation.
- **A remote host that is already compromised.**

## 8. Order of work

All done by 2026-12-24, except the fix of secret's second review:

1. This document, attacked by two independent readers, then pushed.
2. trak at plateau-1, 4aef3e3 or later. Done in `66fe32d`; now at `341c3cd`.
3. `host`, built from the minimal harness on `kernel.Machine`, with `shell` and `backend` adapted to it, then `term`.
4. In parallel, one worktree each: `messaging`, `history`, `tunnel`, `secret` with `frame`, `table`, `chat`, then `approve`, `settings`, `connections`, `web`, `guard` and `cli`.
5. The old engine deleted, in `511b21f`. Sophie uses the modules.
6. The security reviews, the line counts (section 6), and [STATUS.md](STATUS.md).
