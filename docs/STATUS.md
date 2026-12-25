# Status, 2026-12-24

The state of Bittle on the day the old engine was deleted (`511b21f`). Four parts: what is built, what was run and with what result, what was only read, and what is not mature yet. The design is [ARCHITECTURE.md](ARCHITECTURE.md), the choices are [DECISIONS.md](DECISIONS.md), the limits of the protection are [SECURITY.md](SECURITY.md).

## 1. Done

* **The kernel**, `kernel/kernel.go` (253 lines, unchanged since it was given, sha256 `cc8669e8…`) and `machine.go`, which exports it as `kernel.Machine`. Its contract is [KERNEL.md](KERNEL.md).
* **The host**, `host`: many sessions in one trak file, each on its own `Machine`, one loop, resume after a crash. It replaced both earlier hosts, the minimal harness and the engine.
* **The modules**, each its own package with a tiny example host under `examples/`: `shell`, `backend`, `messaging`, `history`, `tunnel`, `secret`, `sshwire` (secret wired into shell and tunnel), `frame`, `approve`, `settings`, `connections`, `web`, `guard`, `cli`, and in `widgets` the table, the chat and the compose box. Two more examples are whole agents: `ask`, the program the README shows, and `restart`, a job that survives `kill -9`.
* **The applications** in `cmd/bittle`: `bittle serve` (the page and its API behind guard, with every module but `term`), `bittle term` (the terminal harness), the cli (`bittle list`, `start`, `send`, `show`, `follow`, `stop`, `link`) and `bittle askpass` (secret's helper).
* **Deleted**: the old engine (the top-level package, `legacy/web`, `legacy/cli`, `rig`, `scenarios`, `clock`, `internal`, backend's engine code) and the minimal harness (`cmd/bittle-min` and its files in `kernel/`). What they decided that still applies is in the host and its tests; see the history note at the end.
* **Sophie** uses the modules now, not the engine.

## 2. Actually run

All on Linux. `go vet ./...` and `go test ./...` pass on `511b21f` (the build machine, 32 cores, Go 1.22; the slowest packages: host 22 s, messaging 8 s, shell 8 s). With `-race`: host (67 s), kernel, shell, web, history and settings pass.

**The kernel, in every reachable state** (`kernel/explore_test.go`, about 3 s), with small timer values, from the zero `Session`, under every event a host that keeps the contract can deliver:

| Run | States | Steps |
|---|---|---|
| Contract as written | 64,504 | 1,892,928 |
| `inbox_empty` answers both ways at any time | 19,524 | 1,125,164 |
| An unanswered message counts as waiting (the host's rule 3.3.7) | 62,488 | 1,830,048 |
| The same, counting waiting times | 29,900 | 412,994 |

Never stuck; ABORT always reaches idle; no job runs past the maximum without a look. Two findings, both in [KERNEL-NOTES.md](KERNEL-NOTES.md): a message can be lost when a watchdog inference is dropped (96 states; the host's rule 3.3.7 closes it, and the third run shows no such state), and after a kill only the owed done moves a job on (1,056 states; the host's `Limits.Kill` bounds it).

**The host** (`go test ./host`, 39 tests): the loop, watchdog turns, refusals, a failing model, the gate (no, edit, stop, a message while it waits, a restart while it waits), resume and a crash at every record group (`TestCrashWindows`), a request killed that goes on, a runner that never answers, compaction, a dropped reply that keeps its message, the two guards, Reconfigure while busy, a `Spec` that fails at load, a slow subscriber, a record that refuses a task, hooks and versions. The rules the minimal harness's tests proved are in `host/jobs_test.go` (DECISIONS.md, term). `TestLoadReadsLittle`: on 10 sessions of 2,000 turns Open reads about 150 items a session (14 ms, against 820 ms for every item).

**Each module's tests**, all passing:

* `shell`: local runs, kill, commands, the output and disk limits, a crash, 20 MB through one answer in about 0.45 s with `-race`, a dial that Close ends, and two real sshd logins, one hop and a two-hop chain with secret's askpass (`TestSSH`, `TestSSHChain`).
* `backend`: the HTTP adapter's streams, whole answers, silence, cancel, errors, a bad stream, a large reply, the key file; the fake.
* `messaging`: 82 parser cases, and bash as the oracle: 3,000 seeded random replies through `bash -n` and a traced run, with substitutions, arithmetic and case among them, and fuzzing (five minutes, nothing after two fixes); done and blocked with the same text, a chat after its program's end, a note for a message that can't be recorded.
* `history`: kinds, outputs, pages, streaming, live waits, and the review's probes; the timings below.
* `secret`: the token rules, the question kinds, token life, hop depth, and a real ssh login against a user-level sshd with a passphrase, an unknown and then a changed host key, after which logs, events, environment, stderr and the test's folders hold no byte of the secret (`TestRealLogin`).
* `connections`: definitions, methods, the record, the scrub, the handler, and each attack of its review (`review_test.go`); `examples/connections`' leak test (below).
* `sshwire`: the targets of hops (users, ports, a port that is no number, a hop past a container) and of tunnels, the options and askpass environment per hop, `Bind` given the started pid and the env (a second bind and a pid not ours are logged).
* `tunnel`, `guard` (with a fuzz target), `approve`, `settings` (20,000 `Spec`s write nothing, about 36 µs each with `-race`), `web`, `cli`, `term`, `widgets`, and `cmd/bittle`'s flags and page.

**The browser tests** (headless browsers driven from node; not part of `go test`):

| Test | What it checked |
|---|---|
| `examples/table/browser.mjs` | the table at 10,000 and 1,000,000 rows: a drag down the scrollbar (two or three requests in flight, not 65), follow mode over a hung endpoint, retries, keys and aria |
| `examples/chat/browser.mjs` | the chat at 10,000 turns (38,194 rows): the timings below; a restart loses and repeats no row |
| `examples/web/browser.mjs` | the sessions widget (stop, rename, move, hide, show hidden, unhide, select by click and Enter, another client's rename live), the status widget and sending, under guard's CSP |
| `examples/approve/browser.mjs` | approve, edit and reject in the page |
| `examples/settings/browser.mjs` | the three editors and the new-session form, with only the expected 400s (about 5.5 s) |
| `examples/connections/browser.mjs` | add, log in, edit the URL from another tab during a login (refused), log out |
| `examples/tunnel/browser.mjs` | in Chromium, Firefox and WebKit, framed and in a tab: a hostile tunnel page can't read the application, its cookie, another tunnel or a CORS-* local server, its fetches, forms, frames and websockets to them are stopped, another site can't frame a tunnel, and a request the agent opens under the person's pointer can't be allowed by that click |
| `cmd/bittle/browser.mjs` | `bittle serve` with a fake endpoint: log in by the printed link, add a connection, start a session, send, see the answer and its program in the chat, refuse the tunnel that program asked for, then `bittle list`, `show` and `link`; no CSP violation or console error (about 5 s) |

**The 10,000-turn timings.** history, from a fresh open, median of three (DECISIONS.md, history): the last 50 items 0.2 to 0.6 ms, a page of 100 anywhere 1.4 to 7.6 ms, the page at a turn 1.8 ms alone and 8 to 10 ms among 49 other sessions (14 ms once on a busy machine, past the 10 ms target), all of one kind 53 to 642 ms against 1 s. On 2026-12-24, after history's rewrite, on a loaded build machine: a search's newest 50 (`before=0`) 2 to 71 ms alone (it was 0.4 to 0.5 s), 8 ms to 0.7 s among 49 sessions, where a rare text still reads the whole file (trak's `Search`, NEEDS.md); the page at a turn among 49 sessions about 15% cheaper than before in runs taken in turn, still near 10 ms, trak's index lines being the rest (DECISIONS.md, history). The chat in Chromium on a loaded 4-core machine: open in 76 to 126 ms (target 1 s), scrolling back median 16.7 ms and p99 16.8 ms a frame (20 / 50 ms), a jump by the scrollbar 70 to 75 ms, by the turn box 16 to 61 ms, to a search result 16 to 26 ms (100 ms), at most 17 row elements. `BITTLE_TIMING=1 go test -run TestTiming ./history` repeats the first.

**The connections leak test** (`examples/connections`): a known key through the page's login, echoed by the endpoint URL-encoded, in base64, JSON-escaped and inside replies (one streamed in 3-byte pieces), refused and its end echoed, `env` run through the connection, a logout. No 4 bytes of it, nor 8 of an encoded form, in the record, the folder's files, the logs, the events, any HTTP answer or the environment. With the scrubbing and the reply check switched off by hand, the same search found the echoes.

**Real models**, all local, without a key:

* **qwen3.5:4b through messaging** ("make notes.txt with 1 to 5, then tell me how many lines it has"): the first reply opened with a right start call and nothing was refused, but the model told the count with `echo` and ended with a bare `done`, so the person never read it. The host's system prompt then stopped teaching `echo` (DECISIONS.md, host).
* **qwen3.5:4b through `bittle term`**, after that change: it opened with the start call and ended with `done TEXT`, so the answer reached the person. With its thinking on, it thought for over two minutes before its first word and the silence limit gave up; `-reasoning none` is for that.
* **qwen3.5:4b through messaging again** (reasoning none; 3 short tasks, 5 minutes): the server was slow, two requests sent nothing for 90 s, so one task was answered. That reply opened with the start call, nothing was refused, and it ended with `done TEXT`, but the TEXT was "See the result above." after an `echo`; the fragment's `done` line now says TEXT holds the result itself (DECISIONS.md, messaging).
* **qwen2.5-coder:1.5b** behind a connection: the connection check (`Check`, a tiny request) passed.
* Older runs of the minimal harness with six models from 1.5B to 35B are in the history note at the end.

**Hostile reviews**, each by a fresh reader:

| Module | What it found and what was done |
|---|---|
| guard | one-time login links instead of the token in a link; every cookie of its name tried; the full header set with `no-store`; `Options` checked, wildcards refused; the token file private and read through one open file; the login answer a page, not a redirect, so a link from another site works |
| host, first | a kill with no bounded done; a hot loop at the gate; slow calls on the loop; appends that a crash could split: requests numbered, `Limits.Kill`, `InboxEmpty` at the gate, the runner off the loop, one record group per task |
| host, second | a dial that never starts left a session running for ever (`Limits.Start`); a closed session still recorded a job's end; a task trak refuses; output queued per chunk; `Event.Version` for a UI that got `lost`; hooks that waited for themselves |
| tunnel, first | the agent could swap a tunnel under the person's approve (ids), close the person's tunnels, forward anywhere the far end reaches (`Allowed` covers loopback only), fill every slot; login failures retried for ever; a data race in `Check`; denylisted headers; 1xx `Set-Cookie` (SECURITY.md) |
| tunnel, second | the agent could steal the person's click on Allow; a tunnel page was a launch point into the person's loopback (its own CSP now); WebKit kept no cookie; a nameless cookie; a target starting with `-`; the agent saw the person's tunnels |
| table | requests that never ended stopped follow mode; a drag queued dozens of requests; no retries; no aria; a token could go to another origin |
| backend | an error could show a raw body; a fake's stall could fire first on Go 1.22 |
| shell | a run on a lost connection waited for ever; Run, Kill and Close could wait on the far end (a write queue now); Close did not end a dial |
| secret, first | yes/no prompts that passed for host-key questions; tokens with no life; inner hops; a newline that cancelled; options that a user config could weaken (SECURITY.md) |
| secret, second | a critical token theft; being fixed now, on its own branch, not in this commit |
| web, messaging, history | web served any file a program linked and hung on a FIFO; a `done`-only reply could run more (`bittle done "$(a)"`); a start call bash would act on; a page cut by `limit` skipped rows for a follower; unbounded waiters and a search from the end that held every match |
| connections | a login during an edit landed on the changed URL; replies echoing the key were passed on; encoded echoes passed the scrub; redirects to another host; `Load` trusted the record (SECURITY.md) |

## 3. Only read

Reviewed, or compiled, but never run:

* **Windows.** Everything builds and vets for Windows. A Windows bash is found by its usual paths; process groups under it, the token file's privacy (its folder's access list), the output file's open without reparse points, and a chain of two ssh hops (Windows' own ssh has no `/bin/sh` for a `ProxyCommand`) are untested.
* **macOS and the BSDs.** runner.sh's path for a dd without `iflag` was measured on Linux (about 8 MB/s); nothing ran on those systems. macOS's own bash 3.2 is too old for runner.sh.
* **Tunnels in a frame in WebKit.** The isolation checks ran in WebKit, but a framed tunnel there gets no cookie (it is third-party) and answers 401; only the widget's Tab was seen to work.
* **Containers and WSL** as run contexts, and an SSH hop after one of them: built, never run.
* **A real far end behind a tunnel** (a notebook server or the like): only test servers.
* **A hosted endpoint with a key**, models larger than 35B, long real sessions, and compaction by a real model.

## 4. Not mature yet

**Over budget.** Go lines without tests, blank lines and comment lines, against ARCHITECTURE.md's budgets (the full table is in ARCHITECTURE.md, section 6, and the command that counts them in DECISIONS.md, "Line counts"):

| Module | Lines | Budget |
|---|---:|---:|
| host | 1,872 | 1,800 |
| history | 966 | 500 |
| connections | 920 | 550 |
| tunnel | 881 (and 278 JS and CSS) | 500 (and 120 JS) |
| web | 743 | 350 |
| secret | 591 | 350 |
| settings | 571 (and 285 JS) | 350 (and 240 JS) |
| messaging | 462 | 200 |
| shell | 724 | 650 |
| guard | 296 | 120 |
| cli | 322 | 300 |
| approve | 196 (and 126 JS and CSS) | 150 (and 100 JS) |
| chat | 677 JS | 600 JS |

The Go total is 10,076 lines against the plan's "about 7,600". DECISIONS.md says, module by module, what the overrun is for.

**Untested areas.**

* `bittle serve` over SSH run contexts end to end: the page's secret questions for a run context were tested in `secret` and `shell`, not through the page.
* The approval, secret and tunnels widgets with a screen reader; dark colours.
* Many sessions with real models at once.
* An idle notification in the chat: not built.

**Open items.**

* secret's second review: the token theft it found is being fixed.
* The guard cookie goes to every port of `127.0.0.1` and `localhost`, so another local user's server that the person opens gets the token, and can log the person out (SECURITY.md, guard). A host name of the application's own would close it; not done.
* A tunnel's cookie goes to every port of its host name (SECURITY.md, tunnel); not fixed.
* On a local run context the agent's programs run as the person: they can read the token file, the browser's storage and a running ssh's environment. Only another account or a container keeps them out (SECURITY.md).
* A two-step ssh login (a password, then a code) fails by design.
* The kernel: no timer after `kill_operational`, a fixed retry pause, and no bound on a reply's length or on turns in a row; the host bounds what it can (KERNEL-NOTES.md).
* A model that never calls `done`, with programs that differ, is not bounded; Stop ends it.

## History

* **The engine** (2026-12-19 to 2026-12-24) was the first Bittle: a Go library with tasks, audits, child sessions, run contexts, a replay backend, a scenario rig and widgets, which Sophie embedded. 13 of its 14 scenarios passed with a fake backend (a real SSH server was never set up), also on the kernel through `kernel.Machine` and with the race detector; 1,000 turns took 8.3 s, against 4.1 s for the same scripts in a plain bash loop, and opening a file of a million turns took 8 ms. Its loop moved onto the kernel on 2026-12-24, and it was deleted the same day. What it did that is kept is in the modules; what was dropped, and why, is in ARCHITECTURE.md, section 6.
* **The minimal harness** (`cmd/bittle-min`, 2026-12-20 to 2026-12-24) ran the kernel from a terminal and became `host` and `term`. With it, six models from 1.5B to 35B (qwen2.5-coder 1.5B and 14B, qwen3.5 4B, gpt-oss 20B, qwen3-coder 30B, qwen3.5 35B-A3B) did three small tasks three times each. From 4B up they mostly wrote runnable bash and handled watchdog turns, but all of them often stopped before a task of several steps was done; only the 35B model finished such tasks alone, two of six. Splitting the stop command into `done` and `ok`, and one example line in the watchdog prompt, stopped the 4B model from calling `done` in watchdog turns. In one run a watchdog program wrote 20 GB in 90 s, which is why a program is killed past 100 GB of output or under 10 GB free.
* The full texts of both are in the git history, before `511b21f`.
