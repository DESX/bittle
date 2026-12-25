# Replaying recorded sessions through the kernel

`replay` (package) and `bittle-replay` (command) check that the current kernel
decides each recorded step as the kernel that recorded it did. The host writes
every event before the kernel gets it and the kernel's state after each change
(`host/record.go`); the kernel is a pure step function (`kernel/kernel.go`). So
every session in a record is a regression test of the kernel.

    go run ./cmd/bittle-replay [-grace 5s -silence 2m ...] FILE.trak ...

It prints, for each session that differs, its first differing step, and a line
per file; it exits 0 when every step is as recorded, 1 when a session differs,
2 on an error. A report reads:

    testdata/corpus.trak, session 4, step 3 of 14: INBOX at 2026-12-24 20:50:01.234
      before:    operational_running, operational_start_time=now - 0.2 s, operational_timeout=now + 0.2 s
      operational_timeout: recorded now - 0.05 s, now now + 0.2 s
      recorded:  operational_running, operational_start_time=now - 0.2 s, operational_timeout=now - 0.05 s
      now:       operational_running, operational_start_time=now - 0.2 s, operational_timeout=now + 0.2 s

Times are shown from the step's own time: "now + 0.4 s" is a timer due 0.4 s
after the event. "the host was asked" lines compare what the kernel asked the
host to do in the step (a prompt of a kind, running a reply, compaction notes,
a reply not run) with the prompts and replies recorded in it.

## How a step is checked

Each step is replayed on its own, from the recorded state before it, so a
difference in one step does not make every later one differ. The step owns what
the record holds between its event and the next: at most one kernel state (none:
the state did not change), and the prompts and replies the host recorded while
the kernel ran.

The record does not hold every input the kernel used. The replay tries each
value that could have been, and the step passes if one choice gives the
recorded state and actions:

| input | how the replay finds it |
|---|---|
| a reply failed (`INFERENCE_DONE`) | a reply recorded as `failed` in the step |
| `STOP`, `KILL`, `SET_WATCHDOG` came from a watchdog program | both |
| `SET_WATCHDOG`'s seconds | the values the state after it shows |
| `InboxEmpty`, `ContextFull` | every sequence of answers, up to 8 questions |
| pieces of a reply (`INFERENCE_PET`, not recorded) | the reply timer the state after shows, if a piece since the last event could have set it |
| the kernel's settings | not found: given (below) |

So the check is weaker than a replay of a full input log: a fault that makes the
kernel decide as it would have for another answer to one of these questions
passes. The three faults in `replay/faults_test.go` show what it does catch.

**Settings** come in by `Reconfigure`, not as events, and are not in the
kernel's part of the record. `bittle-replay` takes them as flags (the host's
`Limits`, default the host's defaults); the package takes
`Options.Settings(session)`. A record whose sessions ran with other settings
differs at the first timer. Joining the settings module's lists by version is
the next step, when a real record needs it.

## The corpus

`replay/testdata/corpus.trak` holds eleven sessions made by the real host and
kernel on `backend.Fake`, with a runner that only pretends to run bash
(`replay/gen_test.go`): a job and done, two turns, watchdog looks that set the
next look, ok, kill, and run too long, a message during a job, a failed request
and a streamed reply, a user's stop, compaction, a silent model, a reply that
came after its job ended, and a host stopped during a job and opened again.
Every event kind the host records is in it; `TestCorpus` checks that. No real
conversation is in it.

- `TestCorpus` replays the kept corpus: sessions recorded by an older kernel.
- `TestFresh` records the same sessions now and replays them: the replay reads
  the record as the current host writes it.
- `TestFaults` builds `bittle-replay` with three deliberate faults in
  `kernel/kernel.go`, through `go run -overlay` (the kernel's file is never
  changed), and checks that each is caught at the right step: the first look at
  a job at twice the time, a job's `done` not heard, and a message that does not
  bring the look closer. It is skipped with `-short`.

## When a difference is meant

A change to the kernel that is meant to decide otherwise will make
`TestCorpus` fail, with the step and the fields. Then:

1. Read each report and check that every difference is one the change means,
   and nothing else: the report shows the first differing step of each session
   only, so after a fix run it again.
2. Write the change and why in `docs/DECISIONS.md` (or `docs/KERNEL-NOTES.md`),
   with the reports' first lines, so a reviewer sees what the old records say.
3. Record the corpus again with the new kernel:
   `go test ./replay -run TestCorpus -update`. It refuses a corpus that lacks
   an event kind; record again if timing left one out.
4. Commit the new corpus with the kernel change, in the same commit, so the
   history shows which kernel recorded which corpus.

Records kept elsewhere (a person's own sessions) differ from then on at the
same steps: that is expected, and old records still open and resume, since
the host restores the last state and does not replay. If a fault test stops
finding its fault because the line it changes moved, it fails saying so: fit
its `from` text to the new kernel.

## Decisions

* New files only: `replay/`, `cmd/bittle-replay/`, this file. The host's record
  is read as it is; nothing was added to it, so the sophie tab's modules are
  untouched. Recording the inputs the replay now guesses (a reply's failure,
  a command's source and seconds, the kernel's answers to `InboxEmpty` and
  `ContextFull`) would make the check exact; that is a change to `host`, for
  whoever owns it, if a fault ever hides behind a guess.
* A command of its own, `bittle-replay`, rather than `bittle replay`: a word in
  `cmd/bittle` would change that module. Moving it there is a few lines.
* Each step is replayed from the recorded state before it, not from the state
  the replay reached: one difference is reported where it starts, and a
  session's later steps still say whether they agree.
* Timeouts are delivered by `Machine.Expire`, as the host delivers them, so a
  change in which timer is taken first shows too.
* The faults are made with `go run -overlay` on the kernel's own source, not by
  a wrapper around `kernel.Machine`: they are mistakes in `step` itself, the
  code this check is for.
