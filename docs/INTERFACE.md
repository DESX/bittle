# Bittle: the interface

What Bittle delivers to an application (Sophie). Code against this file. Changes after the first version are listed at the end.

Three surfaces: a **Go library**, a **command language** (the same in the page, in a terminal and in a session's shell), and **widgets** served over HTTP.

This is the engine. Its loop runs on the kernel ([KERNEL.md](KERNEL.md)); nothing below changed for that.

Module `github.com/desx/bittle`. In an application's module:

```
go get github.com/desx/bittle@main
```

| Package | Holds |
|---|---|
| `github.com/desx/bittle` | `Open`, `Config`, `Engine`: the loop, sessions, tasks, audits, run contexts, settings |
| `github.com/desx/bittle/backend` | The model backend interface, login methods, and the built-in kinds: `fake`, `http`, `replay` |
| `github.com/desx/bittle/legacy/web` | `Handler`: the HTTP API, the live event stream and the widget files |
| `github.com/desx/bittle/cli` | `Main`: the command line, for `sophie <command>` |
| `github.com/desx/bittle/rig` | Scenario files and the generator |

## 1. Go library

```go
func main() {
	bittle.AskpassMain() // must be the first line of main: see 1.4

	e, err := bittle.Open(bittle.Config{
		App:     "Sophie",
		Version: "0.1.0",
		File:    "/home/me/.config/sophie/sophie.trak",
		Folder:  ".sophie",
		Prefix:  "sophie",
	})
	if err != nil { ... }        // trak.ErrLocked: another process has the file
	defer e.Close()              // stops every running script

	mux := http.NewServeMux()
	mux.Handle("/bittle/", http.StripPrefix("/bittle", web.Handler(e)))
	mux.Handle("/", page)
	ln, _ := net.Listen("tcp", "127.0.0.1:7717")
	e.SetAddr("http://"+ln.Addr().String()+"/bittle", token) // lets the command line find this process
	http.Serve(ln, guard(mux))
}
```

### 1.1 Config

```go
type Config struct {
	App       string            // shown in prompts and panels. Default "Bittle"
	Version   string            // the application's version
	File      string            // the trak file, created if missing. Default: DefaultFile(Prefix)
	Folder    string            // the harness folder's name. Default ".bittle"
	Prefix    string            // the command in a session's shell. Default "bittle"
	TimeScale float64           // every engine timer runs this many times faster. Default 1
	Defaults  map[string]string // replaces built-in default settings in a fresh file, e.g. "watchdog.w1": "20"
	Kinds     []backend.Kind    // backend kinds besides the built-in ones; the same Name replaces a built-in
	Logf      func(format string, args ...any) // engine messages. Default: none
}

func Open(cfg Config) (*Engine, error)
func DefaultFile(prefix string) (string, error)  // <user config folder>/<prefix>/<prefix>.trak
func AskpassMain()
```

A fresh file has one backend connected, `fake`, and it is the default. Nothing else is needed for a first run.

### 1.2 Engine

```go
func (e *Engine) Close() error
func (e *Engine) Config() Config
func (e *Engine) SetAddr(url, token string) error  // writes <File>.addr (mode 0600); Close removes it

// Command runs one command of section 2 as the person. stdout is text for
// people, or JSON when args begins with --json. code is the exit code.
func (e *Engine) Command(ctx context.Context, args []string) (stdout string, code int)

// Events. The channel is closed by cancel. A slow reader loses "live" events, never others' turn.
func (e *Engine) Subscribe() (events <-chan Event, cancel func())
```

`Command` is the whole write API: everything a person can do is a command. The page posts commands too.

### 1.3 Backends and login methods

```go
package backend

// A Kind is a type of backend an application offers. One Kind can be connected many times under different names.
type Kind struct {
	Name    string   // "http"
	Label   string   // "Chat endpoint (HTTP)"
	Options []Field  // what a connection needs: url, model list, ...
	Methods []Method // ways to log in; empty: no login needed
	New     func(c Conn) (Backend, error)
}

type Conn struct {
	Name    string
	Options map[string]string
	Clock   *clock.Clock
	File    string // the engine's own trak file (the replay kind reads it)
}

// A Method is one way to log in. Do turns what the person typed into a credential.
type Method struct {
	Name, Label string
	Fields      []Field
	Do          func(ctx context.Context, c Conn, values map[string]string) (Credential, error)
}

type Field struct {
	Name, Label, Desc string
	Secret            bool   // typed into a password box, never logged
	Optional          bool
	Default           string
	Words             []string // a choice
}

type Credential struct {
	Headers map[string]string // sent with every request by the http kind
	Expires time.Time         // zero: unknown or never
	Note    string            // shown in the login panel, e.g. "key ending 3f2a"
}

type Backend interface {
	// Chat sends the conversation and returns the reply. onText gets each piece as it arrives.
	Chat(ctx context.Context, r Request, onText func(string)) (Reply, error)
	// SetCredential gives the backend the credential to use; nil logs out.
	SetCredential(c *Credential)
}

type Request struct {
	Model, Effort string
	Messages      []Message // alternating user, assistant; the first is the base prompt and first message
	Meta          Meta      // which session and turn. Every backend gets it; only the test kinds use it
	Pace          func() float64 // characters per second wanted now, 0: full speed. Only the test kinds use it
}
type Message struct{ Role, Text string } // Role: "user" or "assistant"
type Reply   struct{ Text string; Used, Limit int64 } // tokens in the context after the reply; 0: not reported

// Errors Chat may return (wrapped or not): the engine shows them as states and can wait and retry.
type QuotaError struct{ Until time.Time; Msg string }
type LoginError struct{ Msg string }
```

A backend may also implement `NeedsLogin() bool`; without it, a kind with login methods needs a login first. The fake backend is an ordinary kind: it has a login method, a status and errors like any other, and the engine has no special case for it.

To add a login method to the built-in http kind: `k := backend.HTTP(); k.Methods = append(k.Methods, mine); cfg.Kinds = []backend.Kind{k}`.

Credentials live in the engine's memory only, never in the trak file, and are gone when it exits.

### 1.4 AskpassMain

When a run context needs a password, `ssh` is told to run this same binary to ask for it. `AskpassMain` sees that case in the environment, passes the question to the engine, prints the answer and exits. In every other case it returns at once.

## 2. Commands

In a terminal: `sophie <command>` (through `cli.Main`), sent to the running engine. In a session's shell: the same word, `sophie <command>`. In the page: `POST api/command`.

`S` is a session id such as `s12`. An argument that is just `-` is read from standard input. `--json` as the first word gives JSON (`sophie --json session list`); it also works as the last word of commands that take no free text, such as `session list`, `session show`, `settings show`, `backend list`, `task list`. Anywhere else it is text.

### 2.1 Person

| Command | Does |
|---|---|
| `session start [--name N] [--path P] [--notify person\|S] [--parent S] [--set KEY=VALUE]... [TEXT]` | Starts a session from the default settings, sends TEXT if given. Prints its id |
| `session list [--all] [--under PATH]` | Lists sessions; `--all` shows hidden ones too |
| `session show S [--turns N]` | State and the last N turns |
| `session send S TEXT` | Sends a message. Busy: delivered as an early watchdog turn. Idle: wakes it |
| `session stop S` | Stops the reply and every running script |
| `session name S NAME`, `session path S PATH` | Rename, move |
| `session hide S`, `session unhide S` | Remove from the list, put back |
| `session notify S person\|S2\|none` | Who hears when it stops. `person` and a session can both be set: `person,s3` |
| `session approve S [--edit SCRIPT]`, `session reject S [REASON]` | Approval mode: decide on the waiting script |
| `session connect S` | Opens the run context now (asks for a login if it needs one) |
| `session search TEXT [--in S] [--max N]` | Finds text in names, messages, prompts, replies and output |
| `settings show [defaults\|global\|S]` | Every setting with its value |
| `settings set defaults\|global\|S KEY=VALUE...` | Changes settings, as one change, at once |
| `backend list`, `backend kinds` | Connected backends with status; kinds that can be connected |
| `backend add NAME KIND [OPTION=VALUE]...`, `backend remove NAME` | Connects (or reconfigures), disconnects |
| `backend login NAME METHOD [FIELD=VALUE]...`, `backend logout NAME` | Log in, log out |
| `answer ID TEXT [--remember]`, `answer ID --cancel` | Answers a run context's question (password, host key) |
| `forget` | Drops every remembered run context answer |
| `task list S`, `task show S N` | Tasks and their audits |
| `version` | Application and engine version |

### 2.2 Agent, inside a script

| Command | Does |
|---|---|
| `start LEVEL SUMMARY` | Must be the first command of every script, except one that is only a `done` or `blocked` call (then level 1), and a check script in a watchdog or timeout turn. LEVEL 1 to 4 picks the watchdog limit |
| `chat TEXT` | A line in the chat window |
| `done TEXT`, `blocked TEXT` | Ends the run when the script ends |
| `kill` | From a check script: kills the main script |
| `task start TITLE` | Starts a task, prints the path of its document |
| `task complete TEXT` | Declares it complete: what was done and why it is complete |
| `audit accept\|return\|fixed TEXT` | Only in an audit session: the verdict |
| `session start`, `send`, `stop`, `notify` | If `allow.start` is on. `send`, `stop` and `notify` reach its own children only |
| `session list`, `show`, `search` | If `allow.search` is on |

### 2.3 On the command line only (no engine needed)

| Command | Does |
|---|---|
| `scenario FILE [--file X.trak] [--scale N]` | Runs a scenario file against its own engine |
| `generate --out X.trak [--sessions N] [--turns M] [--full F] [--seed K]` | Writes a big file directly. `--full` (default 1) is the share of turns that have a reply, output and states; a lower share is faster |
| `serve [--addr A] [--file X.trak] [--scale N]` | (the `bittle` command only) the API and a bare test page |

```go
package cli
// Main runs one command and returns the exit code. cfg is the application's Config: it gives the file whose engine to reach.
func Main(cfg bittle.Config, args []string, in io.Reader, out, errOut io.Writer) int
// IsCommand reports whether the word starts a command, so the application can tell it from its own flags.
func IsCommand(word string) bool
```

## 3. HTTP API

All paths are relative to where the handler is mounted. `v` is an optional trak version: the answer is as of that moment. Every answer is JSON unless noted. Writes need the header `X-Bittle: 1` (it stops other sites' pages); access control beyond that is the application's.

| Request | Answer |
|---|---|
| `GET widgets/bittle.js` and other files | The widgets |
| `GET api/events` | Server-sent events, section 3.1 |
| `POST api/command` `{"args": [...]}` | `{"code": 0, "out": "..."}`; put `--json` first and `out` is JSON text |
| `GET api/info` | `{app, version, engine, prefix, v, time, file, host}` |
| `GET api/view/NAME?v=&p.KEY=&sort=COL\|-COL&q=&f.COL=&from=&n=` | Rows, section 3.2 |
| `GET api/text?turn=sN.M&part=prompt\|message\|reply\|output&v=` | Plain text. Live while the turn runs |
| `GET api/text?turn=sN.M&part=all&max=BYTES&v=` | JSON `{prompt, reply, output}`, each `{text, size}`, cut to `max` bytes |
| `GET api/timeline?session=sN&from=MS&to=MS&px=W&v=` | `{start, end, spans: [[fromMs, toMs, state], ...]}` |
| `GET api/settings?scope=defaults\|global\|sN&v=` | `{scope, fields: [...], values: {...}}` |
| `GET api/backends` | `[{name, kind, label, state, note, expires, held, options, methods: [...], default}]`. States: `ready`, `login`, `expired`, `quota`, `failing` (the last request failed for another reason; `note` says why; back to `ready` when one works), `broken` |
| `GET api/kinds` | `[{name, label, options: [...], methods: [...]}]`: what can be connected |
| `GET api/asks` | The questions of run contexts that wait, as in the `ask` event |
| `GET api/waiting?session=sN` | `{waiting, turn, script}`: the script that waits for approval |
| `GET api/version?at=MS` or `?v=N` | `{v, time, latest, first, last}`: which moment is which version |

### 3.1 Events

Each event is JSON in `data:`, with the field `type`:

| type | Fields | When |
|---|---|---|
| `hello` | `v`, `time` | On connecting |
| `append` | `v`, `time`, `paths` | Something was written; `paths` such as `sessions.12.turns.40.exit`. Batched, about 10 a second |
| `live` | `session`, `turn`, `state`, `detail`, `since`, `received`, `bash`, `used`, `text` | Byte counters tick, at most 10 a second for each session. `text` is the end (up to 400 bytes) of the reply or output coming in |
| `backend` | `name`, `state`, `note` | A backend's status changed; `state` as in `api/backends`, or `removed` |
| `notify` | `session`, `name`, `text` | A session with notify set to `person` stopped: show the notification |
| `ask` | `id`, `session`, `text`, `secret`, `canRemember`, `held` | A run context asks for something. `gone: true` when it no longer needs it. `held` says where a remembered answer is kept |
| `beat` | | Every 15 seconds, so that a dead line is noticed |

### 3.2 Views

`{v, total, from, scanning, columns: [...], rows: [{key, n, cells: {...}}]}`. With `sort`, `q` or `f.` a big list is scanned in the background: `total` counts what is found so far, and `scanning` is the share done, below 1 until it is finished.

A column: `{name, label, kind, editable, hidden, words, desc, width}`; kinds `text, num, bytes, time, duration, since, enum, state, tokens`. `since` is a start time to show as time passed. Filters: numbers take `>`, `<` or `=`; words take a comma-separated choice; text matches any part.

| View | Parameters | Rows |
|---|---|---|
| `sessions` | `p.under` folder, `p.all=1` with hidden | `key` `s12`; cells `name, path, state, detail, backend, model, context, turns, created, active, parent, notify, hidden, pending, folder` |
| `status` | `p.session` | One row: `state, since, detail, turn, received, bash, used, backend, model, context, approval, notify, pending, task, parent, name` |
| `turns` | `p.session` | `key` `s12.40`; cells `kind, by, depth, about, started, offset, state, summary, message, chat, result, check, level, received, bash, code, reason, duration, used, file` |
| `tasks` | `p.session` | `title, status, text, doc, audit, started` |
| `backends`, `logins` | | Connections; login attempts |
| `list` | `p.path` any list in the file | Columns from the schema |

In `sessions`, `context` is the run context and `folder` the harness folder. A turn's `state` is `waiting`, `generating`, `approval`, `bash`, `trouble` while it runs, then `refused` (the reply could not be run), `rejected`, `stopped`, `ended`, `killed`, `timeout`, `lost`, `done` or `blocked`; the cell `live` is true while it runs.

Editable cells are written with commands: the table widget does it by itself.

## 4. Widgets

`import { client } from '/bittle/widgets/bittle.js'` defines every element and starts the one live connection of the page. No build step. Each element works alone. Elements use light DOM, so the page's CSS reaches them; their own rules are in `bittle.css`, which the module loads by itself.

### 4.1 client

```js
client.state                     // 'connecting' | 'live' | 'lost'
client.info                      // api/info, after 'hello'
client.command(args)             // Promise of the output text; rejects with Error(text) when code is not 0
client.json(args)                // the same with --json, parsed
client.get(path, params)         // GET api/<path>, adds v while in the past
client.v                         // null: now. A number: the past. Set it to move every widget
client.readOnly                  // true while in the past or not connected
client.addEventListener(type, f) // 'state', 'warp', and every event of 3.1 (event.detail)
client.colours                   // event type -> CSS variable name
```

While `client.v` is set, `command` refuses everything.

### 4.2 Elements

| Element | Attributes | Events and properties |
|---|---|---|
| `<bittle-table>` | `view`, `p-KEY` (view parameters), `name` (where column choices are kept), `sort`, `search` (shows a search box), `filters` (shows filter boxes), `follow` (sticks to the bottom), `onerow` | Fires `select` `{key, row}`, `activate` (Enter or double-click on a read-only cell). `selected` property. `total` property |
| `<bittle-tree>` | `selected`: a session id | `all` shows hidden sessions too. The session tree: virtual folders from the sessions' paths. Loads and follows the sessions by itself; renames in place, moves by dragging, hides. Only rows on screen are in the page. Needs a limited height; it scrolls by itself. Fires `select` `{id}` and `folder` `{path}`. Properties `selected`, `folder` |
| `<bittle-chat>` | `session`, `open` 0, 1 or 2: how far rows are opened at first. 2 is the full log. `search` | A table of turns |
| `<bittle-status>` | `session` | The one-row table |
| `<bittle-timing>` | `session` | Fires `pick` `{time}` on click |
| `<bittle-settings>` | `scope`: `defaults`, `global` or a session id | Fires `applied`. `dirty` property |
| `<bittle-backends>` | | One status button for each backend. Fires `open` `{name}` |
| `<bittle-login>` | `backend` | Choose a method, log in, see the status. Holds a remembered key in page memory only and logs in again by itself when the login expires |
| `<bittle-connect>` | | Adds, changes and removes backend connections |
| `<bittle-ask>` | | Hidden until a run context asks for a password; then shows the question |
| `<bittle-approval>` | `session` | Hidden until a script waits for approval; then the script, Approve, Reject |
| `<bittle-warp>` | | The time-warp bar; sets `client.v` |

`<bittle-table>` and `<bittle-chat>` fill the height of their container, which must have one. Inside, every class name of the widgets begins with `b-`, and the elements themselves carry `bittle-table`, `bittle-chat` and so on, so a page's rules for its own classes do not reach in. Rules for plain elements (`button`, `input`) do, so that widgets look like the page.

Updates are gathered: a widget loads and draws at most every 100 ms (lists of sessions: 300 ms), never twice at once, and not at all while it is hidden.

`widgets/test.html` shows all of them, with no application around it; `bittle serve` prints its address.

Changing an attribute moves the element to the new session, scope or view.

### 4.3 Colours

One scheme, as CSS custom properties on `:root`, with dark values under `prefers-color-scheme: dark`. An application may override them:
`--bittle-generating`, `--bittle-waiting`, `--bittle-bash`, `--bittle-watchdog`, `--bittle-idle`, `--bittle-user`, `--bittle-auto`, `--bittle-resume`, `--bittle-timeout`, `--bittle-approval`, `--bittle-trouble`, `--bittle-auditing`, `--bittle-compact`, and the neutrals `--bittle-fg`, `--bittle-bg`, `--bittle-dim`, `--bittle-line`, `--bittle-accent`.

Session states, the words used everywhere: `idle`, `waiting` (on the network), `generating`, `bash`, `watchdog` (a check is under way while bash runs), `approval`, `trouble` (quota, login or connection; `detail` says which), `auditing`.

## 5. Settings

Keys, for `settings set` and the editor. The editor is drawn from `api/settings`, so nothing here needs to be known by the page.

Session settings (scope `defaults` or a session): `backend`, `model`, `effort`, `context`, `workdir`, `approval`, `compact_at`, `output.max`, `output.watchdog`, `output.keep`, `watchdog.w1` to `w4`, `watchdog.check`, `audit`, `audit_rounds`, `retry.wait`, `retry.every`, `allow.start`, `allow.search`, `children.max`, `children.depth`, `limits.bad_replies`, `limits.turns`, `pace.reply`, `pace.bash`, `prompts.base`, `prompts.watchdog`, `prompts.timeout`, `prompts.compaction`, `prompts.audit`.

Global settings: `bash`, `ssh`, `docker`, `wsl` (the programs to run), `remember` (may answers to run context questions be kept in memory).

`pace.reply` (characters per second) slows the reply of the fake and replay backends so it streams character by character; `pace.bash` (bytes per second) slows the delivery of script output. Both are 0, full speed, by default and act at once when changed, also in the middle of a reply or a script.

`context` is a chain of hops: `local`, `ssh:user@host`, `ssh:user@host:2222`, `docker:container`, `wsl:distribution`, joined by ` > `, such as `ssh:me@box > docker:dev`.

## 6. The fake backend

Connected by default under the name `fake`. Put directives in a message, each on its own line; `backend.FakeHelp` has the full list as text, and so does the command `help fake`.

```
@repeat 1000
<bash>
mkdir -p "work/$TURN" && echo "made by turn $TURN of $TURNS" > "work/$TURN/note.txt"
</bash>
<bash>
ls work | wc -l
</bash>
```

That is 1000 turns that take the scripts in rotation, with `$TURN` (1 to N) and `$TURNS` set in each; the last one calls `done`. Without a script, `@repeat` cycles through built-in ones that make folders and files under `fake-work`.

## The kernel from outside its package

`kernel.go` keeps private names. [`kernel/machine.go`](../kernel/machine.go) exports them without changing them, for a host in another package:

```go
m := kernel.NewMachine(kernel.Settings{Grace: 5, Silence: 120, Retry: 10, WatchdogDefault: 60,
	WatchdogMin: 5, WatchdogMax: 1800, WatchdogProgram: 20}, driver)
m.Inbox(now)                          // and InferenceDone, OperationalDone, WatchdogDone, Stop, Kill, ...
for m.Expire(now) {}                  // the timeouts that are due; m.Next() says when the next one is
st := m.State(); m.Restore(st)        // to keep it and take it up again after a crash
```

`driver` implements `kernel.Driver`, the host contract of [KERNEL.md](KERNEL.md) with exported names. Its methods must not deliver events themselves. A Machine is used from one goroutine at a time.

## Changes

* First version.
* After Joel's update (plan 9.1): `<bittle-tree>`, settings `pace.reply` and `pace.bash`, `Request.Pace`, `NeedsLogin`, the fake backend's loop (section 6).
* With the widgets: `live` carries `detail`, `used` and `text`; `--json` counts only as the first word, or the last one of commands without free text; `api/text` with `part=all`; `api/kinds`, `api/asks`, `api/waiting`; the `beat` event; `ask` with `canRemember` and `held`; turn states listed; class names begin with `b-`; `<bittle-tree all>`.
* For Sophie's NEEDS.md items 2 to 4 (2026-12-24): the http kind's option `silence` (seconds without a piece of the answer before it is given up, default 120); the backend state `failing`; a script that is only `done` or `blocked` needs no start call.
* `kernel.Machine`, `kernel.Driver`, `kernel.Settings`, `kernel.State`: the kernel for other packages (2026-12-24).
* The engine's loop on the kernel; the colour of the backend state `failing` (2026-12-24). No change to this interface.
* A check script needs no start call; the prompt for a message to a busy session says to leave the script running unless the message asks to stop it (Sophie's NEEDS.md item 1, 2026-12-24).
