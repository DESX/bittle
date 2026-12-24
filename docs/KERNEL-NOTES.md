# Notes on the kernel

What the exhaustive check (`kernel/explore_test.go`) and the harness showed. `kernel.go` was not changed for any of it.

Written while the minimal harness and the old engine were the kernel's hosts. Both are deleted; `host` is the one host now and keeps the harness's rules ([ARCHITECTURE.md](ARCHITECTURE.md), section 3.3), so "the harness" below is what `host` does today, and its commands are `bittle done`, `bittle ok`, `bittle kill`, `bittle watchdog` and `bittle post`.

Checked with grace 2, silence 2, retry 1, watchdog default 3, minimum 1, maximum 5, watchdog program 3 (seconds), from the zero `Session`, under every event a host that keeps the contract can deliver. In the harness, `STOP` is `bittle-done` when a job calls it and `bittle-ok` when a watchdog program does; "calls stop" below means either. The three commands are delivered at any moment, also late ones from programs that have ended. A done event only comes if something is in flight, and a timeout only if its timer passed.

## 1. A message can be lost with a dropped watchdog inference

By (c), `infer` empties the inbox into the prompt. If that inference is then dropped because the job ended, and the job had called stop, the kernel finds the inbox empty and goes idle. Nobody answered the message.

State before the last event: `operational_running`, `stop_requested`, `inference = WATCHDOG`, inbox empty, the message in the prompt that is out.

1. `INBOX`, `INFERENCE_DONE`: a job runs.
2. `STOP` from the job, which goes on.
3. `INBOX`: the user writes. The grace passes.
4. `OPERATIONAL_TIMEOUT`, `WATCHDOG_DONE`: the monitor ran. `infer(WATCHDOG)` takes the message.
5. `INFERENCE_DONE failed`: the kernel waits to retry.
6. `OPERATIONAL_DONE`: the retry is dropped, `stop_requested && inbox_empty()`, `idle()`.

The same happens without step 5: `OPERATIONAL_DONE` kills the inference that is out, its `INFERENCE_DONE` is stale, and the settle step goes idle. If the reply came through before the kill, it is given to `not_run`, with the same end.

Found in 96 states with the contract as written.

**The harness works around it** without touching the kernel: its `inbox_empty` is false until a program answered the message, or the user aborted. With that rule the check finds no such state. It should become part of (c): *a message counts as waiting again if the inference that took it ends without its reply being run, unless the user aborted.*

## 2. After a kill of the job, only contract (b) moves things on

The assertion "no state has `operational_running` with no timer set and nothing else in flight" is false when read to the letter. Shortest case: `INBOX`, `INFERENCE_DONE`, `ABORT`. Without an abort: `OPERATIONAL_TIMEOUT`, `KILL from_watchdog`, `WATCHDOG_DONE`.

In every such state (1056 of them) `kill_operational` was called, so the done event is owed by contract (b). There is none where the job was not told to end. But if a process can't be killed, the session hangs, and a message typed then waits as well.

## 3. How long a message can wait

The aim was: the grace period plus any inference already out. The measured maximum, not counting time with an inference, is **6 s: twice the watchdog program limit** and not the grace of 2.

A message that arrives while a watchdog program runs waits for its end (up to the limit). If that program calls stop, the timer is set to now, and the monitor runs before the model is asked (up to the limit again). In the other case it is the grace plus one monitor run. So the bound is

    max(grace, watchdog program limit) + watchdog program limit + inferences

In practice the monitor is a `tail` that takes milliseconds. An inference that fails adds its silence limit and the retry pause each time.

## 4. What the watchdog timeout does not bound

* **A reply.** The limit is on silence, and every piece starts it again. A model that never stops writing is never cut off. The host can cap the length of a reply.
* **A chain of watchdog turns.** Without stop or kill, each watchdog program leads to the next inference at once. A real small model did this for three turns in a row.
* **A custom monitor that calls stop.** The chain then ends without the model having looked, and "no job runs past the maximum without a look" fails. The harness's monitor is a fixed `tail`.

## 5. Small things, none of them wrong

* A job that called stop and ends while a compaction is out gets one more inference, since that branch always asks.
* A job that called stop and is then killed by a watchdog program leaves the session idle, without a turn that looks at the result.
* `ABORT` with a message waiting does not go idle: it asks the model about the message. That looks intended.
* A message that arrives in a retry pause does not shorten it, and is not in the prompt that is sent again.
* Retries have a fixed pause and no limit. A wrong key is tried every 10 seconds until the user aborts.
* Time is in whole seconds, so a timer can fire up to a second early.

## 6. Three questions from the owner, 2026-12-24, answered by reading

**(1) A failed inference is resent every `inference_retry_seconds`, forever. What if the failure is permanent, such as a bad key?** In the kernel, nothing ends it: `INFERENCE_DONE` with `failed` sets `retry_pending`, and `INFERENCE_TIMEOUT` resends, again and again. A message that comes meanwhile waits in the inbox, since `INBOX` starts nothing while `inference != NONE`. The host sends the same prompt each time. So the model, which is never reached, gets nothing new until an `ABORT`. This is the one way the kernel alone leaves a session without new information, and only a host can end it, because only the host knows that a failure is permanent. **Covered by both hosts.** The minimal harness stops the session after 5 failed requests in a row (`stopFails`): `halt`, so `ABORT`, then idle, with the reason shown. A new message tries again, at most 5 more times. The engine treats a refused login as needing one, shows "needs login", and goes on after the login. Other errors are tried 3 more times, then end the run in trouble. The new host keeps the minimal harness's rule and shows the stop to the person. It adds nothing larger: the owner's decision, ARCHITECTURE.md section 3.4.

**(2) If a compaction request fails because the context is too long, can the resend ever succeed?** No, not as the hosts were. The kernel calls `resend()`, and both hosts sent the same conversation again: the minimal harness the whole history plus the compaction request, the engine the whole conversation. A request that is too long stays too long. Worse, in the minimal harness `context_full()` stays true, since the token count only changes with a successful reply. So after the stop at 5 failures, every new message starts a compaction that fails in the same way. **The host makes the failure visible and adds nothing more**, as the owner decided. After 5 failures the session stops, says why, and goes idle. The person can lower the context limit or pick a model with a larger window. Shortening the request in the host would be machinery for a rare edge (ARCHITECTURE.md, section 3.4).

**(3) `infer` empties the inbox. If the kind became `COMPACTION`, does the chat message survive into the next prompt?** Yes, in both hosts. The kernel turns the kind into `COMPACTION` inside its own `infer`, after the host was asked whether the context is full, and calls `host.infer(COMPACTION)` instead. The minimal harness then moves the inbox into the pending prompt (`asked`), and sends it with the compaction request after it. `new_context` then makes the next prompt from the notes and that same `asked` ("nobody has answered the prompt yet"). `waiting` stays set, because a compaction reply answers no message (`carried` is false for `COMPACTION`). The engine compacts before it takes any message (`upTo` stays at the last one used), so the message waits for the new conversation. If the compaction is stopped, the message stays pending as well: `halt` clears only `waiting`, and the text stays in `asked`. **Covered by both; the new host keeps the minimal harness's way.** The owner confirmed this is as wanted: the message waits for the compaction to end and is never a reason to stop it.

## What held

In all modes: never stuck; at most one inference, one job and one watchdog program at a time; no kill for something that isn't there; `idle()` exactly when the session goes quiet; after `ABORT` no timer runs, and with every order of the owed ends, good or failed, the session is idle or has taken up the message that waited; no job runs longer than the maximum without a look (5 s measured, 5 s allowed).
