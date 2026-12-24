# Status, 2026-12-19

Everything in the plan's sections 3, 4, 7 and 9 (with 9.1) is written and has now been run on Linux. 13 of the 14 scenarios pass; number 12 (a real SSH server) was not run. The last pass was made on the code as it is now, against trak's working tree, which had uncommitted changes at the time.

## On the kernel (branch engine-kernel, 2026-12-24)

The loop of a run, from a message to idle, is now `kernel/kernel.go`, through `kernel.Machine` (`drive.go`). What the engine had besides stays as it was: approval, start levels, checks, compaction, run contexts, tasks, audits, children, the record. The interface did not change. The kernel's time is milliseconds of engine time, so the scenarios' tiers below a second still work.

* All 13 scenarios pass on it, also with Go's race detector, and a new one, 15: a stop in the middle of a script, a message while a check runs, a message while the reply to a look is made and the script ends meanwhile.
* Sophie's case with qwen3-coder:30b (a 40 s job, a question 4 s in), three runs each: before the change to checks and the prompt, the job was killed in 2 of 3; after it, in none, and `finished` was printed each time. The answer to the question reached the chat in 2 of 3 before and 3 of 3 after.
* The widgets in a headless Chromium: every element and tab, no page errors, a message typed in the page answered.
* `kill -9` of the engine in the middle of a script: as before, no script is left and the session is idle, "interrupted: the engine was closed".
* Different from before: a message while a check runs waits for the check's end (it used to as well, but now by the kernel's rule); a check reply that can't be run is asked for again, as before; four checks in a row past their limit end the looking until the next watchdog time, as before.

## Run and passed

| What | How |
|---|---|
| Loop with variation, 1000 turns with real files | scenario 01 |
| Watchdog tiers, a hanging check, a check that kills | scenario 02; also at `--scale 100`, with tiers of 200 ms |
| Message to a busy session | scenario 03; two in a row as well |
| Compaction, the missing marker and its one retry, going on after it failed twice | scenario 04 |
| Output cut for the model, the full file on disk | scenario 05; 3 MB of output checked to the byte, output with a zero byte and bad UTF-8 ran without trouble |
| Syntax errors, the missing start call, limits on bad replies and turns | scenario 06 |
| Quota, expired login | scenario 07 |
| Approve, reject, edit | scenario 08 |
| Audits: no verdict, returned and mended, fixed by the auditor, rounds used up | scenarios 09 and 14 |
| Children, their limit, notify on idle to a parent and to another session | scenario 10 |
| Pace, changed on the way | scenario 11; through the event stream: 183 characters/s at a setting of 200, 985 bytes/s at 1000 |
| A run context that can't be reached | scenario 13 |
| An http endpoint that never answers: given up after `silence` | `go test ./backend`, with 0.3 s |
| A backend whose requests fail shows `failing`, with the reason | `go test .`, a refused connection |
| A reply that is only `done` or `blocked` needs no start call; anything more still does | `go test .`, 13 cases. All 13 scenarios passed again after these three changes (2026-12-24) |
| Stop of a script that ignores the polite signal, with a child | gone by force after about 3 s |
| `kill -9` of the engine in the middle of a script | no script left; after a restart the session goes on and is told |
| Web API, all widgets and tabs of the test page, sending from the page | Chromium, no page errors |
| Hop chains (`ssh`, `docker`, `ssh > docker`) | only with small stand-in scripts for `ssh` and `docker`: the quoting and the runner work, no real remote was used |

`go vet` and the build pass for Windows too, but nothing was run there.

## Measured

4 cores, with other work on the machine (load 4 to 7), so the times vary between runs.

| What | Time |
|---|---|
| 1000 turns at full speed, before | 11.9 s and 13.8 s |
| 1000 turns at full speed, now | **8.3 s** |
| The same 1000 scripts in a plain bash loop, no engine | 4.1 s |
| Opening a file with a million turns in one session | 8 ms |
| A page of 100 turns anywhere in that million | under 10 ms |
| Generating 10,000 full turns | 1.2 s |
| Generating a million turns, `--full 0.01` / `--full 0` | 7.9 s / 6.6 s |

Where the 8.3 ms of a turn go: 6.4 ms from starting the script to its recorded end, 1.7 ms getting the reply and checking its syntax, under 0.2 ms the engine's own work between those. No timer is waited for. Two process starts per turn were removed: the syntax check runs in a copy of the runner, and `bittle start` is a shell function. What is left on top of plain bash is mostly two forks per turn, one for the check and one that reports the exit code. So 1000 turns are not instant: about half of the time is bash and the commands in the scripts.

## Fixed in this round

* A session whose run context could not be reached tried again without end, at full speed, and filled the file. It now stops once; the message goes out with the next one. The same held for a compaction that failed while a message waited.
* An audit that ended in the moment its owner stopped could leave the owner on "auditing" for good. Found by reading; not reproduced.
* Quiet messages counted as waiting messages.
* All four reports in Sophie's `docs/NEEDS.md` (strip colours, "For" in the past, selecting while following, the moving left column) and its remark on the context size in the past. Each was checked in Chromium.
* The test page's left column covered the tabs.

## Not tested, or unsure

* **SSH and containers for real.** `ssh localhost` has no known host key here and docker is not installed; nothing was set up for it. Scenario 12 and the questions of a run context (passwords, `bittle answer`) have never run.
* **Windows.** Named pipes and process groups under Git Bash are unseen, and process starts are much slower there.
* **Real model endpoints.** Only the fake backend was used.
* **A million turns with `--full 1`.** By the rate above about two minutes.
* **In the widgets:** dragging in the tree, the approval and question panels, the login form and dark colours were not tried.
* **Pace and watchdog.** With `pace.bash` set, a script counts as running until its output was shown, so slow pacing brings watchdog turns for quick scripts.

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
| 4 Widgets | `legacy/web/widgets/`, served by `legacy/web/web.go` |
| 9 Test rig | `backend/fake.go`, `backend/replay.go`, `clock/`, `rig/`, `scenarios/` |
| 9.1 Update from Joel | the fake backend as an ordinary kind, `@repeat` with several scripts, `pace.reply` and `pace.bash`, `<bittle-tree>` |

## Left out

* Plateau 2 (3.10): port forwarding and a live terminal. A hop chain and one connection per session are in place for both.
* Login methods other than an API key: the plan leaves them to the application.
* Endpoints that don't speak chat completions: each would be another backend kind.
* Answers to questions from a second SSH hop: it runs in batch mode, so it needs a key that works without asking.
* Going on by itself after an engine restart: interrupted sessions are idle and say so.

## For Joel to confirm

The points marked (assumed) in section 7 are built as written, and `docs/DECISIONS.md` lists what I chose where the plan was silent. The ones most worth a look: an accepted audit does not wake the session, children start from their parent's settings, and trouble stops a session unless `retry.wait` is on.
