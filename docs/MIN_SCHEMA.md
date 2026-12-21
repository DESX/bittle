# The record of the minimal harness

One trak file, `.bittle/bittle.trak` unless `-trak` says otherwise, holds all sessions. The schema is in `kernel/store.go` and is written in the file itself, so `less` is enough to read one.

Each session is an item of `sessions`, with these lists:

| List | One item is |
|---|---|
| `events` | an event, written before the kernel gets it: kind, the second, and what else it carries |
| `kernel` | the kernel's `Session` struct after an event, field by field. The last item is the current state |
| `inbox` | a message, with its source: `user`, or `callback from program 3` |
| `notes` | a line from the harness to the model, such as "The user interrupted." |
| `prompts` | what was new to the model |
| `replies` | a reply, the prompt it answers, the context size, and its use: `run`, `not_run`, `notes` (it replaced the context), `dropped`, `failed` (the text is the reason) |
| `programs` | a program, its kind, its process group, the file with its full output, and its `end`: how, seconds, bytes |
| `looked` | the version of the file when the user last looked at the session, for the recap |

## Choices

* **A state is only written if the event changed it.** Pieces of a reply mostly change nothing, and the last item is right either way.
* **Texts are written once.** An `INFERENCE_DONE` event has no text: the reply comes right after it. A prompt holds only what is new, since the answered prompts and replies before it are the rest.
* **The key never gets in.** It is replaced by `[key]` in everything recorded or shown.
* The output itself is not in the file, only its path.

## Starting again

The last `kernel` item is the kernel's state. The conversation is the prompts whose replies were `run` or `not_run` since the last `notes`. Whatever has a higher version than the last prompt has not been told to the model yet.

What the state says was in flight is reported as over, in this order:

1. `OPERATIONAL_DONE`. A job can't be reattached. If its process still runs, it is killed first, after a look at `/proc` that it is still that program.
2. `WATCHDOG_DONE`.
3. `INFERENCE_DONE`, failed.

The job comes first because the kernel then wants no more watchdog turns about it. The clock starts at the last recorded second or at the real time, whichever is later.
