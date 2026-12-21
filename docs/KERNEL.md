# The kernel and its host

[`kernel/kernel.go`](../kernel/kernel.go) decides, for one session, what runs next. It is one `Session` struct and one function, `step(event, now)`. It starts no process, calls no model, reads no clock and keeps no text. All of that is the host's, behind the `Host` interface.

## What the kernel keeps track of

* One inference slot: `OPERATIONAL` (the next program), `WATCHDOG` (a look at a running program) or `COMPACTION` (notes that replace the context).
* One operational program, the job.
* One watchdog program, a short script that looks at the job.
* Three timers, in absolute seconds.

## The host contract

The kernel is correct only for a host that keeps all of this.

* **(a)** Every `infer` or `resend` ends in exactly one `INFERENCE_DONE`, also after `kill_inference`.
* **(b)** Every program run ends in exactly one done event, also after a kill: `OPERATIONAL_DONE` for `run_operational`, `WATCHDOG_DONE` for `run_watchdog` and `run_monitor`.
* **(c)** `infer` empties the inbox into the prompt.
* **(d)** `context_full` is false right after `new_context`.
* **(e)** Events for one session are delivered one at a time.
* **(f)** The host owns the three timers. After each step it reads `inference_timeout`, `operational_timeout` and `watchdog_timeout` (absolute seconds, 0 means off), and delivers the matching `TIMEOUT` event when the clock passes one.

Three things follow and are easy to miss:

* A done event is never delivered from inside a host call, since `step` is still running then (e).
* A kill can come twice for the same thing, and can cross with an ordinary end. The host still reports one end.
* `idle` can be called on a session that is already idle.

What running it showed about this contract, including one gap in (c), is in [KERNEL_NOTES.md](KERNEL_NOTES.md).

## Events

| Event | Sent when |
|---|---|
| `INBOX` | a message was put in the inbox |
| `ABORT` | the user wants everything to stop |
| `INFERENCE_DONE` | the model's reply is complete (`text`), or `failed` |
| `INFERENCE_PET` | a piece of a reply arrived |
| `OPERATIONAL_DONE`, `WATCHDOG_DONE` | that program ended |
| `INFERENCE_TIMEOUT`, `OPERATIONAL_TIMEOUT`, `WATCHDOG_TIMEOUT` | that timer passed |
| `SET_WATCHDOG` | a program asked for the next look in `seconds` |
| `STOP` | the job says there is nothing to do after it; or a watchdog program says to let the job run |
| `KILL` | a watchdog program says to kill the job |

`from_watchdog` tells which of the two programs sent the last three.
