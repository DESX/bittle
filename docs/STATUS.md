# Status of the kernel and the minimal harness, 2026-12-21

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

The traces are in [KERNEL-NOTES.md](KERNEL-NOTES.md).

**The hypothesis:** this text can be the production kernel, if the host contract gets the one addition below. Every scenario ran on it unchanged.

## What I would change in the kernel, and why

1. **The lost message.** Either contract (c) says that a message waits again when its inference is dropped, or the kernel remembers that the dropped inference carried one and doesn't go idle. The first needs no change to the text.
2. **A timer after `kill_operational`.** Now a job that can't be killed hangs the session for good.
3. **A limit on the length of a reply and on turns in a row.** The kernel does not bound a model that streams forever or never calls stop; a real one repeated the same broken reply at least 16 times. The harness now bounds both from outside: a reply past 256 KB fails, five failed requests in a row stop the session, and so does the same program five times in a row. A model that never calls stop with programs that differ is still not bounded.
4. **A growing retry pause.** A wrong key is tried every 10 s; the harness stops the session after five tries.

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
* the same program five times in a row: a warning the third time, a stop the fifth; watchdog turns that let the job go on do not count. Five failed requests in a row stop the session; a reply past the length limit counts as failed
* a program that writes past the output limit is killed, and so is one that runs while too little is free on the disk (tested with a limit of 1 MB and a floor above any disk's size)
* two sessions at once, a switch, the recap, the notice of a question
* `kill -9` in the middle of a job, and at 24 different moments: the sessions go on, the leftover process is ended, the trak file is valid
* the model adapter against a test server: errors, a cut-off reply, a request ended in the middle, a code fence, and the key in no file but the output of the program that printed it

## Ran, with real models

Three models, all without a key: two small ones on this machine, a larger one on another machine through a tunnel. No OpenRouter key was in the environment, so OpenRouter was **not** tried.

On 2026-12-21 one command, `bittle-stop`, was split: `bittle-done` ends a task, `bittle-ok` lets a job go on from a watchdog turn. The system prompt's line on ending a task changed with it: only in the last program, after the needed output was seen. **Before** is the version with `bittle-stop`, **after** the one with the two commands. Each model did each task three times with each version, 54 runs in all. The before runs were made anew, because the older ones were not equal in number. Three runs show large differences only.

The tasks, the same in both versions except for the command name in the third:

* **fix**: a small Python program fails on an empty line. Run it, fix it, tell the total. Up to two more user lines help, the last one names the cause.
* **long**: `echo start; sleep 60; echo end`, with a look every 15 s, and a question typed meanwhile.
* **steps**: three steps in three programs, one for each reply.

| | 1.5B before | 1.5B after | 4B before | 4B after | 14B before | 14B after |
|---|---|---|---|---|---|---|
| **Early stops**: went idle with the task unfinished (fix and steps, 6 runs) | 1 | 0 | 4 | 2 | 5 | 6 |
| **Wrong command**: `bittle-done` in a watchdog program | not possible | 0 | not possible | **6 of 11 programs** | not possible | 0 of 8 |
| **Wrong command**: `bittle-ok` in a job | not possible | 2, both in one job | not possible | 0 | not possible | 0 |
| fix: right total without another user line | 0 of 3 | 0 of 3 | 0 of 3 | 1 of 3 | 0 of 3 | 0 of 3 |
| fix: right total in the end | 0 of 3 | 0 of 3 | 0 of 3 | 1 of 3 | 1 of 3 | 1 of 3 |
| steps: all three, one for each reply | 0 of 3 | 0 of 3 | 0 of 3 | 1 of 3 | 0 of 3, once all in one program | 0 of 3 |
| long: runs in which a long job was started | 1 of 3 | 0 of 3 | 3 of 3 | 3 of 3 | 1 of 3 | 2 of 3 |
| long: watchdog programs that let the job go on | 0 of 4, all hit the limit | none ran | 4 of 5, one kill | **1 of 11** | 4 of 4 | 8 of 8 |
| long: the question answered during the job, where it was asked during it | 0 of 1 | no job | 3 of 3 | 2 of 2 | 1 of 1 | 1 of 2 |

The models are qwen2.5-coder:1.5b, qwen3.5:4b with `-reasoning none`, and qwen2.5-coder:14b.

**What the split did:**

* **14B: no difference.** It always used the right command, but it had never mixed up the two meanings before either. It stops early as often as before: the first program of nearly every task still ends with the command, also when its output is needed.
* **4B: better at ending tasks, worse in watchdog turns.** It stopped early half as often, and twice finished a task of several turns alone, which no model had done before. Names and wording changed together, so this does not tell which of them helped. But it now calls `bittle-done` in watchdog turns. In one run it did so five times in a row, although the error named the right command each time; in another it corrected itself two turns later. The job is not harmed by it: it goes on, and the model is asked again at once, which costs a model turn each time.
* **1.5B: nothing to conclude.** Most of its replies are not bash.

So the rename does not cure early stops, and the confusion it was meant to prevent shows up as a visible error now, in one of three models.

**Then one line was added to the watchdog prompt:** `For example: echo "It goes on."; bittle-ok`. Only the long task was run again, three times on each model. "Before" here is the "after" column above, the same runs.

| | 1.5B before | 1.5B after | 4B before | 4B after | 14B before | 14B after |
|---|---|---|---|---|---|---|
| Watchdog programs that let the job go on | none ran | 3 of 8 | 1 of 11 | 3 of 5 | 8 of 8 | 3 of 3 |
| `bittle-done` in a watchdog program | 0 | 0 | 6 of 11 | **0 of 5** | 0 of 8 | 0 of 3 |
| Early stops: went idle before the job had run (3 runs) | 0 | 0 | 0 | 1 | 1 | 2 |
| Runs in which a long job was started | 0 of 3 | 2 of 3 | 3 of 3 | 2 of 3 | 2 of 3 | 1 of 3 |

* **4B: the example helped.** It no longer called `bittle-done` in watchdog turns, and three of its five watchdog programs let the job go on, against one of eleven. Two of its programs did nothing of the kind: one only set the next look, one ran `cat /dev/zero` and hit the limit.
* **14B: no difference.** It used the right command before and after. Its early stops come from leaving out the `sleep`: then there is no job to watch, and it calls `bittle-done` at once. It also called `bittle-kill` in a job twice, which is refused.
* **1.5B:** it copied the example word for word and let a job go on three times. In another run it put `bittle-ok` in a job 15 times in a row, each refused.

**A disk filled quickly.** In one 4B run the job was `echo start | { sleep 60; cat /dev/zero; }` and a watchdog program ran `cat /dev/zero` again. Within about 90 seconds the two output files held 20 GB. The files were deleted after the run. Since then a program is killed when its output passes 100 GB, or when less than 10 GB is free on that disk (`-max-output`, `-min-free`). With `cat /dev/zero` and a 1 GB limit the file reached 1.13 GB before the kill, since the size is checked every 50 ms.

Other things seen: the 4B model made up its own input data in three of six fix runs and gave the total of that; the 14B model left out the `sleep` in three of six long runs, and once printed "Command ended after 60 seconds" without having waited. The 14B model writes runnable bash in every program and the 4B model nearly always, with some prose in front. An earlier single run in which the 14B model ignored the typed question was not typical.

A longer explanation of `bittle-stop` in the system prompt was tried on 2026-12-20. The 14B model still stopped too early, and in watchdog turns it now called `bittle-kill`, four times out of four. That prompt was dropped.

### Larger models, 2026-12-24

Is stopping early a problem of small models? Three larger models were pulled on the build machine (32 cores, no GPU) and run with the same three tasks, three times each, with the build of that day (`bittle-done`, `bittle-ok`, the watchdog example, the stop for repeats). The three models from before ran again with the same build. OpenRouter was not tried: its key is kept behind another project's guard, which gives it to no agent, so it stays for the owner to provide.

| | 1.5B | 4B | 14B | gpt-oss 20B | qwen3-coder 30B | qwen3.5 35B-A3B |
|---|---|---|---|---|---|---|
| Programs that ran without a shell error | 3 of 25 | 11 of 11 | 21 of 21 | 9 of 9 | 18 of 18 | 27 of 27 |
| **Early stops**: idle with the task unfinished (fix and steps) | 1 of 6 | 5 of 6 | 5 of 6 | 3 of 6 | **6 of 6** | 4 of 6 |
| Finished alone, with no extra user line | 0 of 6 | 0 of 6 | 0 of 6 | 0 of 6 | 0 of 6 | **2 of 6** |
| long: a long job was started | 0 of 3 | 1 of 3 | 3 of 3 | 2 of 3 | 0 of 3 | 3 of 3 |
| long: watchdog turns that let the job go on | 0 | 1 | 7 | 2 | 0 | 10 |
| long: `bittle-done` in a watchdog program | 0 | 0 | 0 | 0 | 0 | 0 |

* **No, it is not only small models.** qwen3-coder 30B stopped early in every run: it ends its first program with `bittle-done`, also when it has to see the output, and it left out the `sleep` in every long run. The 14B model did the same as before.
* **qwen3.5 35B-A3B did best.** It is the only model that finished a task of several turns alone: it ran the program, read it, fixed it and printed `total 42` in three programs, and did the three steps in three programs, with `bittle-done` only at the end. It handled ten watchdog turns without a mistake. It still stopped early in four of six.
* **gpt-oss 20B** often answered with a tool call instead of text. The harness takes that as an incomplete reply, and stopped the session after five in a row, as it should. Its fix runs say nothing about the model; supporting tool calls would be a change to the adapter.
* **The 1.5B and 4B numbers of this round are not comparable** with the earlier ones: other work on the same 4-core machine slowed the 4B model to 55 to 76 s a reply, and the tasks have time limits. The models on the build machine were not affected.
* No model of any size called `bittle-done` in a watchdog program.
* These runs had the harness's early look (fixed the same day, DECISIONS.md): a job started for a message was looked at after 5 s instead of 15. All rounds above had it, so they compare.

**The loop coped with all of it:** broken scripts, prose, cut-off replies, needless kills and early stops never left a session stuck. The 1.5B model repeated the same broken reply until its time was up. Since then the harness warns a model the third time it sends the same program, and stops the session the fifth time, as an abort would.

With its thinking on, the 4B model needed 36 s to say hello, and used up 400 tokens without a program when it was given a job.

## Did not run

* OpenRouter, models larger than 35B, long real sessions, compaction by a real model.
* macOS (it compiles). Windows is not supported by the minimal harness.
* Many sessions with real models at once.

## Known gaps

* A program that outlives a killed harness is ended, not taken up again.
* The programs run with the user's rights, and can find the key if they look for it (DECISIONS.md).
