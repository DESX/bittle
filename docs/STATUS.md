# Status of the kernel and the minimal harness, 2026-12-20

The older engine and widgets were not changed for this; their status is in [STATUS-engine.md](STATUS-engine.md).

## Built

* `kernel/kernel.go`, committed as it was given and not changed since (sha256 `cc8669e8…`), and its contract, [KERNEL.md](KERNEL.md).
* The minimal harness, `cmd/bittle-min`: about 1,800 lines in six files next to the kernel. That is more than the few hundred first asked for. The record and the recovery take about 400, the terminal about 300. Its only dependency is trak.
  * Many sessions on one event loop, with `/new`, `/sessions`, `/switch`, `/abort`, `/log`, `/help`, `/quit`.
  * One trak file for everything, see [MIN_SCHEMA.md](MIN_SCHEMA.md), and going on from it after a stop or a crash.
  * Any OpenAI-compatible server (`-base-url`), with or without a key, or a fake model.
* The exhaustive check of the kernel and the scenarios, all in `go test ./kernel` (10 s).
* A new README.

## The kernel, in every reachable state

| Run | States | Steps |
|---|---|---|
| Contract as written | 64,504 | 1,892,928 |
| `inbox_empty` answers both ways at any time | 19,524 | 1,125,164 |
| An unanswered message counts as waiting (what the harness does) | 62,488 | 1,830,048 |
| The same, counting waiting times | 29,900 | 412,994 |

* **Never stuck:** holds.
* **ABORT reaches idle:** holds, for every order of the owed ends. With a message waiting it goes on to answer that instead.
* **No job without a timer and nothing else in flight:** false to the letter. In 1,056 states the job was killed and its end is owed by the contract. In no other state.
* **Counterexample, found with an extra check:** a user's message can be lost, in 96 states. The harness works around it.

The traces are in [KERNEL_NOTES.md](KERNEL_NOTES.md).

**The hypothesis:** this text can be the production kernel, if the host contract gets the one addition below. Every scenario ran on it unchanged.

## What I would change in the kernel, and why

1. **The lost message.** Either contract (c) says that a message waits again when its inference is dropped, or the kernel remembers that the dropped inference carried one and doesn't go idle. The first needs no change to the text.
2. **A timer after `kill_operational`.** Now a job that can't be killed hangs the session for good.
3. **A limit on the length of a reply and on watchdog turns in a row.** A model that streams forever, or never calls stop, is not bounded.
4. **A growing retry pause.** A wrong key is tried every 10 s until the user aborts.

The wait of a message is also longer than "grace plus inference": a watchdog program under way and one monitor run come on top. The README says so.

## Ran, with the fake model and the real program

All pass, on a clock 20 times faster; also with Go's race detector (before the last changes to the model flags).

* a quick command; a job that is looked at, left to go on, then killed; a job that ends by itself after a look; a watchdog program that hangs
* a line typed while a job runs: answered after the grace, the job goes on
* a job that ends while the watchdog reply is being made, also when that reply carried a message
* compaction in the middle of a job
* ABORT while generating, running, in a watchdog reply, in a watchdog program and in a retry pause; the second Ctrl-C leaves
* two failed requests, then success; a silent model
* a background job that posts back; a late command from an ended program is refused
* 2 MB of output, cut for the model, complete on disk; a printed `user:` line does not pass for the user
* two sessions at once, a switch, the recap, the notice of a question
* `kill -9` in the middle of a job, and at 24 different moments: the sessions go on, the leftover process is ended, the trak file is valid
* the model adapter against a test server: errors, a cut-off reply, a request ended in the middle, a code fence, and the key in no file but the output of the program that printed it

## Ran, with real models

No OpenRouter key was in the environment, so OpenRouter was **not** tried. These were short conversations with the local server.

**qwen2.5-coder:1.5b**, four conversations, 2 to 7 s for a reply:

* Runnable bash: yes when the request named the commands (in a code fence, which was stripped). No for "print hello and the date": it answered in prose, bash complained, and it commented on the errors in prose until the time was up. The loop kept going.
* Stop: it called it when it copied the request, and in watchdog turns.
* Watchdog turns: each came on time and got a script, `sleep 5; bittle-stop`, that was as long as the limit. The limit ended most of them before the stop. No harm to the job.

**qwen3.5:4b**, three conversations:

* "Say hello": right at once, `echo "Hello!"` and `bittle-stop`, after 36 s, nearly all of it thinking.
* A job of 100 s with 400 tokens for a reply: failed. All three replies were cut off while it was thinking, so nothing ran.
* With `-reasoning none`, 7 to 26 s for a reply: **everything worked.** It ran a job of 60 s. "What is 2+3?", typed after 25 s, was answered 15 s later in a watchdog turn, "2+3 is 5", with a `bittle-stop` that let the job go on. Two more looks did the same. At the end it reported and stopped. One line of prose got into the last script.

## Did not run

* OpenRouter, large models, long real sessions, compaction by a real model.
* macOS (it compiles). Windows is not supported by the minimal harness.
* Many sessions with real models at once.

## Known gaps

* A program that outlives a killed harness is ended, not taken up again.
* Nothing limits the disk space a program's output takes, except the watchdog.
* The programs run with the user's rights, and can find the key if they look for it (DECISIONS.md).
