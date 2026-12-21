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
3. **A limit on the length of a reply and on turns in a row.** A model that streams forever, or never calls stop, is not bounded. A real one repeated the same broken reply at least 16 times.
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

Three models, all without a key: two small ones on this machine, a larger one on another machine through a tunnel. No OpenRouter key was in the environment, so OpenRouter was **not** tried. These are single runs of each task, not statistics.

| | qwen2.5-coder:1.5b | qwen3.5:4b, `-reasoning none` | qwen2.5-coder:14b |
|---|---|---|---|
| Runnable bash | seldom: only when the request named the commands. Mostly prose, or made-up output | yes, apart from one line of prose | yes, every program |
| Code fence | often | no | in one of seven conversations; stripped |
| Called stop | sometimes, by copying it | yes, often too early | yes, always too early when the task had steps |
| Watchdog turn: let a 60 s job go on | came on time, but its script (`sleep 5; bittle-stop`) mostly hit the limit. Later it never got a long job started | yes, 3 of 4 looks; the job ended during the fourth. In a second run it left out the `sleep`, so there was no job | yes, 4 of 4 looks with one line, `bittle-stop` |
| Answered a question typed during the job | no | yes, after 15 s: "2+3 is 5" | **no**: it let the job go on and ignored the question |
| Fix a small Python bug (three user lines at most) | no: "The total is 0." over and over until the time was up | yes, on the third line, which named the cause | no: both its fixes were wrong, though the third line named the cause |
| Three steps in three programs, on its own | not tried | two of three, then stop | one of three, then stop |
| Seconds for a reply | 2 to 10 | 5 to 36 | 1 to 23 |

**No model finished a task of several turns without another line from the user.** The two larger ones put `bittle-stop` at the end of nearly every program, also when they had to see its output first. The session then goes idle, as it should.

I tried a longer explanation of `bittle-stop` in the system prompt. The 14B model still stopped too early, and in watchdog turns it now called `bittle-kill`, four times out of four, and began the job again each time. That prompt was dropped. My guess at the cause: one command means "I am done" in a job and "let it run" in a watchdog turn, and the example in the prompt ends with it. Two names would be the next thing to try. That is the host's side; the kernel's `STOP` can stay.

**The loop coped with all of it:** broken scripts, prose, cut-off replies, needless kills and early stops never left a session stuck. But nothing ends a model that repeats the same broken reply; the 1.5B model did so until its time was up. It ends when the user aborts.

With its thinking on, the 4B model needed 36 s to say hello, and used up 400 tokens without a program when it was given a job.

## Did not run

* OpenRouter, models larger than 14B, long real sessions, compaction by a real model.
* macOS (it compiles). Windows is not supported by the minimal harness.
* Many sessions with real models at once.

## Known gaps

* A program that outlives a killed harness is ended, not taken up again.
* Nothing limits the disk space a program's output takes, except the watchdog.
* The programs run with the user's rights, and can find the key if they look for it (DECISIONS.md).
