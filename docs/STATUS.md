# Status, 2026-12-19

Everything in the plan's sections 3, 4, 7 and 9 (with 9.1) is written, plus what sections 1 and 5 need from Bittle. **Nothing has been run.** No session, no scenario, no generator, no page in a browser.

Checked:

* `gofmt`, `go vet` for Linux and Windows, static builds for both.
* One small test: the generated trak schema parses and every default setting fits its own rule.
* `bash -n` on the runner, `node --check` on every widget module and the test page's script.
* The code was read against the plan. That reading found and fixed, among others: wrong exit codes over a slow SSH link, a stopped session that could go on showing "waiting", a local connection closed under a new run, and half replies that could have been run as scripts.

## Done

| Plan | Where |
|---|---|
| 3.1, 7 The loop, watchdog, timeout, compaction, approval, trouble | `loop.go`, `execute.go`, `compact.go`, `session.go` |
| 3.2 Output files and cutting | `execute.go`, `internal/shell/runner.sh` |
| 3.3 Tasks and audits | `task.go` |
| 3.4 Commands | `commands.go`, `cli/` |
| 3.5, 3.6 Children, notify | `engine.go`, `commands.go`, `session.go` |
| 3.7 Run contexts and their questions | `internal/shell/`, `ask.go` |
| 3.8 Settings | `settings.go`, one table for schema, defaults, editor and commands |
| 3.9 Backends and login | `backends.go`, `backend/` |
| 4 Widgets | `web/widgets/`, served by `web/web.go` |
| 9 Test rig | `backend/fake.go`, `backend/replay.go`, `clock/`, `rig/`, `scenarios/` |
| 9.1 Update from Joel | the fake backend as an ordinary kind, `@repeat` with several scripts, `pace.reply` and `pace.bash`, `<bittle-tree>` |

## Try first

1. `go build ./cmd/bittle && ./bittle scenario scenarios/02-watchdog.txt`, then the others in order.
2. `./bittle serve`, open the address it prints, and send a message.
3. `./bittle generate --out big.trak --sessions 1000 --turns 1000`, then `./bittle serve --file big.trak`.

## Unsure

* **Speed of 1000 turns.** No wait is left in the path, but every turn starts a few processes (`bash -n`, the script, its commands) and writes about seven events. My estimate is 5 to 10 ms a turn, so 5 to 10 seconds for 1000, not "instantly". It is not measured. Process starts are much slower on Windows, so expect more there.
* **A million generated rows in seconds.** With `--full 1` a turn is about eight events, so a million turns is eight million. That may take much longer than seconds; `--full 0.01` is far lighter. Not measured.
* **Windows.** Local scripts need a `bash` program. The one first in the path may be the Linux subsystem's, where paths look different; the setting `bash` picks another. The runner uses named pipes and process groups, which I have not seen working under Git Bash.
* **SSH questions.** Asking for a password through this same program depends on the version of `ssh`; older ones may insist on a terminal.
* **The widgets in a browser.** Scrolling through the window of rows, the jump with the bar, and selecting text while rows arrive are written carefully but unseen. Looks will need adjusting.
* **Pace and watchdog.** With `pace.bash` set, a script counts as running until its output was shown, so slow pacing brings watchdog turns for quick scripts.
* **Two scenarios depend on timing** (08 sleeps a second after `reject`; 02 counts checks), so a very slow machine can fail them. 12 needs an SSH server on the machine.

## Left out

* Plateau 2 (3.10): port forwarding and a live terminal. A hop chain and one connection per session are in place for both.
* Login methods other than an API key: the plan leaves them to the application.
* Endpoints that don't speak chat completions: each would be another backend kind.
* Answers to questions from a second SSH hop: it runs in batch mode, so it needs a key that works without asking.
* Going on by itself after an engine restart: interrupted sessions are idle and say so.

## For Joel to confirm

The points marked (assumed) in section 7 are built as written, and `docs/DECISIONS.md` lists what I chose where the plan was silent. The ones most worth a look: an accepted audit does not wake the session, children start from their parent's settings, and trouble stops a session unless `retry.wait` is on.
