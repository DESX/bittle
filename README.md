# Bittle

Bittle is a toolkit for agents whose every reply is one bash program. The model has no tools to pick from: its reply runs, and it gets the program's output. A long program goes on while the model looks at it now and then, and a message typed meanwhile reaches the model soon.

The toolkit has four layers:

* **A kernel**, [`kernel/kernel.go`](kernel/kernel.go): one step function that decides, for one session, what runs next. It does no input or output.
* **One host**, [`host`](host): sessions in one [trak](https://github.com/DESX/trak) file, each on the kernel; it asks the model, runs the replies, records everything and resumes after a crash.
* **Opt-in modules**, each its own Go package: messaging, history, the web API, tunnels, logins and more (the list is below). The host switches none on by itself.
* **Applications** that pick modules: `bittle serve`, a page in the browser; `bittle term`, a terminal harness for trying models; the `bittle` command line, a client of a running `bittle serve`. [Sophie](https://github.com/DESX/sophie) is an application outside this repository built from the same modules.

## Install

You need Linux, bash and Go 1.22 or newer.

    git clone -b kernel https://github.com/DESX/bittle
    cd bittle
    go build ./cmd/bittle
    ./bittle -h

The toolkit described here is on the branch `kernel`; `main` still holds an older program.

There are three ways in: `bittle serve` for a page in the browser, `bittle term` for a terminal, and [your own agent](#build-your-own-agent) in Go.

## Quick start: `bittle serve`

You need a model behind a chat-completions endpoint (the common `/v1/chat/completions` form), such as a local server on `http://127.0.0.1:11434/v1`.

    ./bittle serve

It listens on `127.0.0.1:7717` (`-addr`; port 0 picks a free one), keeps everything in `bittle/bittle.trak` in your config folder (`-data FILE`), and prints a link:

    bittle serve: open this link in a browser; it works once (bittle link makes another)

      http://127.0.0.1:7717/_bittle/login?code=...

1. **Open the link.** It logs this browser in and works once; `./bittle link` prints a new one while the server runs.
2. **Add a connection.** Under "Model connections", "Add a connection": name it `main`, the URL up to its version (`http://127.0.0.1:11434/v1`), the model's name, and a login method: `none` for a local server, or a key, typed into the page and held in memory only. "Check" sends a tiny request. A session asks the connection `main` unless its `model` setting names another.
3. **Start a session.** Under "New session", a name, optionally a folder and a run context (this machine, or SSH, a container, WSL), then Start. Pick it in the list and type into the box under the chat; Enter sends.

The page also has approval mode (a setting, `approve`), the session's own settings, the defaults and the global settings, and the tunnels the agent asked for. `./bittle serve -h` lists the flags.

From a terminal, against the same server (if you gave serve `-data FILE`, give it here too, before the command: `./bittle -data FILE list`):

    ./bittle list
    ./bittle start NAME "the first message"
    ./bittle send 1 "and another"
    ./bittle show 1 --last 3
    ./bittle follow 1

`./bittle -h` lists every command.

## Quick start: `bittle term`

`bittle term` is the terminal harness, mainly for trying a model. It needs no server and no login:

    ./bittle term -url http://127.0.0.1:11434/v1 -model NAME -reasoning none
    ./bittle term -url https://HOST/v1 -model NAME -key-env API_KEY

`-reasoning none` keeps a model that thinks first from thinking for minutes. A key comes from a variable (`-key-env`) or a file (`-key-file`), never from the command line. Each line you type goes to the current session as a message; you see the reply as it streams, the program's output, the agent's messages and the session's state. `:new NAME`, `:ls`, `:go N`, `:stop` and `:quit` are the commands; `./bittle term -h` lists them and the flags. Ctrl-C leaves, and so does the end of the input once every session is idle, so `echo TASK | ./bittle term ...` works in a pipe. Everything is kept in `.bittle/term.trak` (`-file`), and the next start goes on from there.

## Build your own agent

An agent is a Go program that opens a host with a model, a runner and the modules it wants. This one answers a question about the files in a folder. It needs no model to try: without `-url`, a scripted one answers. You don't need the clone from above. In an empty folder:

    go mod init example.com/ask
    go get github.com/desx/bittle@kernel

Save this as `main.go` (it is [`examples/ask`](examples/ask/main.go)):

```go
// Command ask answers one question about the files in a folder.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/shell"
)

func main() {
	folder := flag.String("folder", ".", "the folder to ask about")
	url := flag.String("url", "", "a chat-completions endpoint, up to its version; without it a scripted model answers")
	name := flag.String("model", "", "the model's name")
	keyEnv := flag.String("key-env", "", "the environment variable that holds the key, if the endpoint needs one")
	effort := flag.String("reasoning", "", `sent as reasoning_effort, such as "none"; empty: not sent`)
	flag.Parse()
	if flag.NArg() != 1 {
		log.Fatal(`give one question in quotes, after the flags: ask -folder DIR "How many files are here?"`)
	}
	dir, err := filepath.Abs(*folder)
	check(err)
	check(os.MkdirAll(filepath.Join(dir, ".bittle"), 0o700))
	h, err := host.Open(host.Options{
		File: filepath.Join(dir, ".bittle", "ask.trak"), // every session is kept here
		Modules: []host.Module{messaging.Module(), {Name: "ask",
			Prompt: "You answer questions about the files in the current folder. Never change a file. Name the file each fact comes from."}},
		Spec: func(s *host.Session) (host.Spec, error) { // what this session runs with
			own := fmt.Sprintf(".bittle/s%d", s.Number()) // the runner's files: a folder for each session
			spec := host.Spec{Runner: shell.Runner(shell.Options{Workdir: dir, Folder: own})}
			if *url == "" {
				spec.Model = backend.Replies("bittle start 1 \"Looking\"\nbittle done \"There are $(ls | wc -l) files.\"")
				return spec, nil
			}
			o := backend.HTTPOptions{URL: *url, Model: *name, KeyEnv: *keyEnv}
			if *effort != "" {
				o.Body = map[string]any{"reasoning_effort": *effort}
			}
			model, err := backend.NewHTTP(o)
			spec.Model = model
			return spec, err
		},
	})
	check(err)
	defer h.Close()
	for _, old := range h.Sessions() {
		old.Stop() // a question that was interrupted would go on
	}
	s, err := h.Start("ask")
	check(err)
	over := make(chan bool)
	h.Subscribe(func(e host.Event) {
		switch {
		case e.Session != s.Number():
		case e.Kind == "messages": // the agent's words for the person
			var m messaging.Message
			o, err := h.File().Latest().Object(e.Path)
			check(err)
			check(o.Decode(&m))
			fmt.Printf("%s: %s\n", m.Kind, m.Text)
		case e.Kind == "note": // the host's, such as a model that can't be reached
			fmt.Println("note:", e.Text)
		case e.Kind == "state" && (e.Text == "idle" || e.Text == "broken"):
			close(over)
		}
	})
	s.Send("user", flag.Arg(0))
	<-over
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
```

Then fetch what it imports, and run it:

    go mod tidy
    go run . "How many files are here?"

It prints

    start: Looking
    done: There are 3 files.

With a real model, here one on a local server, and then one behind a key:

    go run . -url http://127.0.0.1:11434/v1 -model NAME -reasoning none "Which Go version does go.mod ask for?"
    go run . -url https://HOST/v1 -model NAME -key-env API_KEY "Which Go version does go.mod ask for?"

What to know before you change it:

* **`Spec`** says what each session runs with. The model is anything with the `Chat` method of `host.Model`; `backend` has the one for chat-completions endpoints and the scripted one.
* **A module** can be as small as a name and a `Prompt`, as `ask` is here. It can also add commands that programs call, and lists to the record.
* **Give each session's runner a `Folder` of its own**, as here. A runner ends the programs an earlier one left in its folder, so two sessions in one folder end each other's.
* **Programs run as you.** "Never change a file" is a request to the model, not a protection; see [who can reach it](#who-can-reach-it).
* **The record** is `.bittle/ask.trak` in the folder. One process at a time can have it open.

Where to start:

| You want | Start from |
|---|---|
| a program without a page | [`examples/messaging`](examples/messaging/main.go), or `ask` above |
| a page with a chat | [`examples/chat`](examples/chat/main.go) |
| settings that are saved | [`examples/settings`](examples/settings/main.go) |
| a job that survives a restart | [`examples/restart`](examples/restart/main.go) |

`go doc github.com/desx/bittle/host` is the reference; add a name, such as `go doc github.com/desx/bittle/host.Module`, for one type.

### Restarts

A restart ends running programs; the model is told, and asked what to do next. Reopen the same file with `host.Open` and the session goes on. Let a long job keep its place in a file, so running it again continues.

[`examples/restart`](examples/restart/main.go) shows it with a scripted model and a program that counts to 12, a number a second. In the clone:

    go run ./examples/restart

It prints its process id. While it counts, kill it from another terminal with `kill -9 PID`, then run the same command again. The model is told that the host was stopped, runs its program again, and `restart-example/count.txt` ends with 1 to 12, none missing and none twice.

## Who can reach it

* **Loopback.** `bittle serve` listens on `127.0.0.1` unless `-addr` says otherwise, and each tunnel on a loopback port of its own.
* **A token, always, on loopback too,** since the agent's own programs can reach loopback. `guard` checks it on every request, with the Host and the exact Origin, and refuses cross-site requests.
* **A one-time login link** carries a code, never the token: opening it sets the token as a cookie, and the link is spent. An unused one ends after 24 hours.
* **The token file**, `FILE.token` beside the record (mode 0600), keeps the token across restarts and is how the command line finds the server.
* **Programs run as you, with your rights, without asking** (unless approval mode is on for that session). On a local run context they can read the token file, and anything else you can. Use a container, a remote host or an account of its own for a model you don't trust. A program is killed if its output passes 100 GB or the disk has less than 10 GB free.

[docs/SECURITY.md](docs/SECURITY.md) says what each module protects and what it does not.

## Modules

| Module | What it is |
|---|---|
| [`kernel`](kernel) | the step function and `Machine`, which a host drives |
| [`host`](host) | the one host: sessions, the loop, the record, resume |
| [`shell`](shell) | runs programs on this machine, over SSH, in a container or WSL, or a chain of those |
| [`backend`](backend) | the model adapter for chat-completions endpoints, and a scripted fake for tests |
| [`messaging`](messaging) | the agent's messages to the person: every reply opens with `bittle start LEVEL "message"` |
| [`history`](history) | the whole session as plain text, to the agent (`bittle history`) and over HTTP |
| [`web`](web) | the HTTP API: sessions, sending, the event stream, program output, `client.js` |
| [`guard`](guard) | who may reach the HTTP: the token, login links, the token file, security headers |
| [`cli`](cli) | the command line as a client of `web` |
| [`settings`](settings) | typed values in three scopes, which supply each session's model, runner and limits |
| [`connections`](connections) | named model connections and their logins, held in memory |
| [`approve`](approve) | approval mode: each job waits for the person to approve, edit or reject it |
| [`secret`](secret) | ssh passwords and host keys asked of the person, never stored |
| [`tunnel`](tunnel) | SSH tunnels to web UIs at the far end, each on its own origin |
| [`frame`](frame) | the widget that shows a tunnel's page inside the application |
| [`widgets`](widgets) | the shared look, the table, the chat and the compose box |
| [`term`](term) | the terminal harness |

Most have a small example host under [`examples/`](examples); [`ask`](examples/ask) and [`restart`](examples/restart) there show how to build an agent.

## The kernel

[`kernel/kernel.go`](kernel/kernel.go) is 253 lines: a `Session` struct and `step(event, now)`, with 12 events and 3 timers. It calls its host to ask the model and to start and kill programs. The host reports each end as another event. After a crash, the host loads the last state and reports what was in flight as over.

It guarantees three things, if the host keeps the [contract](docs/KERNEL.md):

1. **A message is seen soon, also while a program runs.** The model gets it within the grace period, plus any inference or watchdog program already out and one quick look at the program's output.
2. **No job runs past the watchdog maximum without the model looking.** The job goes on during the look.
3. **Nothing in a watchdog context outlives its timeout.** For a program that is its running time. For a model reply it is the time without a new piece, not the total length.

A test goes through every state the kernel can reach with small timer values, 64,504 of them. It found one gap in the contract, which the host closes; [the notes](docs/KERNEL-NOTES.md) describe it.

## Comparison

What happens to a command that takes long, and to a message typed meanwhile. The links are the sources.

| | Runs each command as | A command that outlives its limit | A message typed mid-command |
|---|---|---|---|
| Bittle | a fresh process | keeps running; the model is given a short watchdog turn to look, then lets it run, or kills it | pulls the watchdog in to a short grace period |
| mini-swe-agent | [a fresh `subprocess.run` call, no kept shell](https://github.com/SWE-agent/mini-swe-agent) | is killed at a per-command timeout, [30 s by default in its adapter docs](https://docs.nvidia.com/nemo/fabric/integrations/harness-integrations/mini-swe-agent) | not checked here |
| Codex CLI | a session the model can poll and write to | control returns to the model after a bounded wait with the output so far; the model polls again, [each poll a full model turn, empty polls at least 5 s apart](https://upd.dev/openai/codex/issues/13733) | not checked here |
| Pi | its bash tool | runs until done: [the timeout is optional with no default](https://pi.dev/packages/@cad0p/pi-bash-timeout) | [waits until the current response and its tool calls finish, then guides the next response](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/usage.md) |
| Claude Code | its Bash tool | [times out after 2 minutes by default, up to 10 on request; it can then be moved to the background, where it goes on](https://code.claude.com/docs/en/tools-reference) | not checked here |

The table was checked on 2026-12-20. These tools change quickly.

## More

* [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): the design, each module's contract and interface, its line budget.
* [docs/SECURITY.md](docs/SECURITY.md): what is protected and what is not.
* [docs/DECISIONS.md](docs/DECISIONS.md): the choices the design left open, module by module.
* [docs/STATUS.md](docs/STATUS.md): what was built, what was run, what is not mature yet.

## Tests

`go test ./...` runs the tests. The browser tests are the `browser.mjs` files under `examples/` and `cmd/bittle`. They need Node, and two variables: `PLAYWRIGHT`, a `playwright-core` folder, and `CHROMIUM`, a `chrome-headless-shell` binary (a full Chromium also asks for a favicon, and the tests count its 404 as an error). To get both, outside the clone, and run one from the repository's root:

    mkdir ~/bittle-browser && cd ~/bittle-browser
    npm init -y && npm install playwright-core
    npx playwright-core install chromium-headless-shell
    export PLAYWRIGHT=~/bittle-browser/node_modules/playwright-core
    export CHROMIUM=$(ls ~/.cache/ms-playwright/chromium_headless_shell-*/*/chrome-headless-shell | tail -1)
    cd -
    node examples/settings/browser.mjs

## Licence

MIT, see [LICENSE](LICENSE).
