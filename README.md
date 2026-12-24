# Bittle

Bittle is a small kernel for agent harnesses: one step function that decides, for one session, what runs next. Around it, this repository has its one host, `host`, with modules and applications on it, among them `bittle term`, a minimal terminal harness; and an older engine with a web interface, which other programs embed until the modules replace it.

The model has no tools to pick from. Every reply is run as one bash program, and the model gets its output.

## Install

You need Linux, bash and Go 1.22 or newer.

    git clone https://github.com/DESX/bittle
    cd bittle
    go build ./cmd/bittle

## Quick start

`bittle term` is the minimal terminal harness. It needs a model behind an OpenAI-compatible API, such as a local server:

    ./bittle term -url http://127.0.0.1:11434/v1 -model NAME -reasoning none   # none: no minutes of thinking first
    ./bittle term -url https://openrouter.ai/api/v1 -model NAME -key-env OPENROUTER_API_KEY

A key comes from a variable (`-key-env`) or a file (`-key-file`), never from the command line. Each line you type goes to the current session as a message; you see the reply as it streams, the program's output, the agent's messages and the session's state. `:new NAME`, `:ls`, `:go N`, `:stop` and `:quit` are the commands, `:help` lists them, and `bittle term -h` lists the flags. Ctrl-C leaves, as does the end of the input once every session is idle, so `echo TASK | ./bittle term` works in a pipe.

A program is killed if its output passes 100 GB or the disk has less than 10 GB free.

**The programs run as you, with your rights, without asking.** Use a container or an account of its own for a model you don't trust.

Everything is kept in `.bittle/term.trak` (`-file`), and the next start goes on from there.

## The kernel

[`kernel/kernel.go`](kernel/kernel.go) is 253 lines: a `Session` struct and `step(event, now)`, with 12 events and 3 timers. It calls its host to ask the model and to start and kill programs. The host reports each end as another event. The kernel itself does no waiting and no input or output. After a crash, a host loads the last struct and reports what was in flight as over.

It guarantees three things, if the host keeps the [contract](docs/KERNEL.md):

1. **A message is seen soon, also while a program runs.** The model gets it within the grace period, plus any inference or watchdog program already out and one quick look at the program's output.
2. **No job runs past the watchdog maximum without the model looking.** The job goes on during the look.
3. **Nothing in a watchdog context outlives its timeout.** For a program that is its running time. For a model reply it is the time without a new piece, not the total length.

A test goes through every state the kernel can reach with small timer values, 64,504 of them. It found one gap in the contract, which the host has to close. [The notes](docs/KERNEL-NOTES.md) describe it.

## trak and Sophie

* [trak](https://github.com/DESX/trak) is the file format and library Bittle keeps its sessions in: append-only, readable as text, with the whole history.
* [Sophie](https://github.com/DESX/sophie) is an application that shows agent sessions in the browser. It uses the engine in this repository: the Go library at the top level, the `bittle` command and the web widgets. Since 2026-12-24 the engine's loop runs on the kernel, through `kernel.Machine`. Their interface is in [docs/INTERFACE.md](docs/INTERFACE.md).

## Comparison

What happens to a command that takes long, and to a message typed meanwhile. The links are the sources.

| | Runs each command as | A command that outlives its limit | A message typed mid-command |
|---|---|---|---|
| Bittle | a fresh process | keeps running; the model is given a short watchdog turn to look, then lets it run, or kills it | pulls the watchdog in to a short grace period |
| mini-swe-agent | [a fresh `subprocess.run` call, no kept shell](https://github.com/SWE-agent/mini-swe-agent) | is killed at a per-command timeout, [30 s by default in its adapter docs](https://docs.nvidia.com/nemo/fabric/integrations/harness-integrations/mini-swe-agent) | not checked here |
| Codex CLI | a session the model can poll and write to | control returns to the model after a bounded wait with the output so far; the model polls again, [each poll a full model turn, empty polls at least 5 s apart](https://upd.dev/openai/codex/issues/13733) | not checked here |
| Pi | its bash tool | runs until done: [the timeout is optional with no default](https://pi.dev/packages/@cad0p/pi-bash-timeout) | [waits until the current response and its tool calls finish, then guides the next response](https://github.com/earendil-works/pi/blob/main/packages/coding-agent/docs/usage.md) |
| Claude Code | its Bash tool | [times out after 2 minutes by default, up to 10 on request; it can then be moved to the background, where it goes on](https://code.claude.com/docs/en/tools-reference) | not checked here |

The table was checked on 2026-12-20. These tools change quickly.

## What has been run

On Linux:

* the kernel, in every reachable state;
* the minimal harness with the fake model: long jobs, messages in between, compaction, abort, failed requests, several sessions, and being killed at any moment;
* the minimal harness with six models from 1.5B to 35B, in short conversations. From 4B up they mostly wrote runnable bash and handled watchdog turns, but all of them, also at 30B, often stopped before a task of several steps was finished. Only qwen3.5 35B-A3B finished such tasks alone, two of six. The smallest mostly wrote prose;
* the engine: 13 of its 14 scenarios and a new one, with the fake backend, also on the kernel and with the race detector; its widgets in a headless Chromium.

Not run: OpenRouter with a real key, models larger than 35B, long real sessions, compaction by a real model, macOS, the engine over a real SSH connection or on Windows. The minimal harness did not support Windows.

`go test ./kernel` repeats the first in a few seconds; the minimal harness's tests are the host's now (`go test ./host ./term`). Details are in [docs/STATUS.md](docs/STATUS.md) for the kernel and the minimal harness, and in [docs/STATUS-engine.md](docs/STATUS-engine.md) for the older engine.

## Licence

MIT, see [LICENSE](LICENSE).
