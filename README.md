# Bittle

Bittle is a toolkit for agents whose every reply is one bash program. The model has no tools to pick from: its reply runs, and it gets the program's output. A long program goes on while the model looks at it now and then, and a message typed meanwhile reaches the model soon.

The toolkit has four layers:

* **A kernel**, [`kernel/kernel.go`](kernel/kernel.go): one step function that decides, for one session, what runs next. It does no input or output.
* **One host**, [`host`](host): sessions in one [trak](https://github.com/DESX/trak) file, each on the kernel; it asks the model, runs the replies, records everything and resumes after a crash.
* **Opt-in modules**, each its own Go package: messaging, history, the web API, tunnels, logins and more (the list is below). The host switches none on by itself.
* **Applications** that pick modules: `bittle serve`, a page in the browser; `bittle term`, a terminal harness for trying models; the `bittle` command line, a client of a running `bittle serve`. [Sophie](https://github.com/DESX/sophie) is an application outside this repository built from the same modules.

## Install

You need Linux, bash and Go 1.22 or newer.

    git clone https://github.com/DESX/bittle
    cd bittle
    go build ./cmd/bittle
    ./bittle -h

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

From a terminal, against the same server (`-data` if you gave it to serve):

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

Each has a small example host under [`examples/`](examples).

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

`go test ./...` runs the tests; the browser tests are the `browser.mjs` files under `examples/` and `cmd/bittle`.

## Licence

MIT, see [LICENSE](LICENSE).
