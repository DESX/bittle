# Bittle

Bittle is a small kernel for agent harnesses. It is one step function that decides, for one session, what runs next: a request to the model, the program the model wrote, or a short look at a program that takes long. Everything else is the host's: the model API, the processes, the clock, the text, the user interface.

The model has no tools to pick from. Every reply is one bash program, and the model gets its output.

## What it guarantees

Each holds if the host keeps the [contract](docs/KERNEL.md).

1. **A message is seen soon, also while a program runs.** The model gets it within the grace period, plus any inference or watchdog program already out and one quick look at the program's output.
2. **No job runs past the watchdog maximum without the model looking.** The job goes on during the look.
3. **Nothing in a watchdog context outlives its timeout.** For a program that is its running time. For a model reply it is the time without a new piece, not the total length.

A test walks through every state the kernel can reach with small timer values, 64,504 of them, and checks this and more. It found one gap in the contract, which the host has to close; see [the notes](docs/KERNEL_NOTES.md).

## The kernel

[`kernel/kernel.go`](kernel/kernel.go) is 253 lines: a `Session` struct and `step(event, now)`. There are 12 events and 3 timers. The step function changes the struct and calls the host, which starts and kills things and reports each end as another event. It does not wait, start goroutines or read the clock. A saved struct is all a host needs to go on after a crash: it reports what was in flight as over. The contract is in [docs/KERNEL.md](docs/KERNEL.md).

## Try it

The minimal harness is a line-based chat in the terminal, for Linux. It needs Go 1.22 and bash.

    go build ./cmd/bittle-min

    ./bittle-min -fake                                                       # no model; -h says what it understands
    ./bittle-min -base-url http://127.0.0.1:11434/v1 -model NAME             # a local server with an OpenAI-compatible API
    OPENROUTER_API_KEY=... ./bittle-min -model NAME                          # OpenRouter

A line you type is a message. `/new`, `/sessions` and `/switch` handle several sessions, which run at the same time. `/help` lists the rest. Ctrl-C stops what runs, a second one leaves. Everything is kept in `.bittle/` in the working directory, and the next start goes on from there.

**The programs run as you, with your rights, without asking.** Use a container or an account of its own for anything you don't trust a model with.

## Status

Early. Checked so far, on Linux:

* the kernel, in every reachable state;
* the minimal harness, in scenarios with a fake model: long jobs, messages in between, compaction, abort, failed requests, several sessions, and being killed at any moment;
* short conversations with two small local models.

Not checked: OpenRouter with a real key, large models, long real sessions, macOS. The minimal harness does not run on Windows.

This repository also holds an older, larger engine (a Go library, the command `bittle` and web widgets). It does not use this kernel. See [docs/INTERFACE.md](docs/INTERFACE.md).

## Comparison

What happens to a command that takes long, and to a message typed meanwhile:

| | Runs each command as | A command that outlives its limit | A message typed mid-command |
|---|---|---|---|
| Bittle | a fresh process | keeps running; the model is given a short watchdog turn to look, then lets it run, or kills it | pulls the watchdog in to a short grace period |
| mini-swe-agent | [a fresh `subprocess.run` call, no kept shell](https://github.com/SWE-agent/mini-swe-agent) | is killed at a per-command timeout, [30 s by default in its adapter docs](https://docs.nvidia.com/nemo/fabric/integrations/harness-integrations/mini-swe-agent) | not checked here |
| Codex CLI | a session the model can poll and write to | control returns to the model after a bounded wait with the output so far; the model polls again, each poll a full model turn, [empty polls at least 5 s apart](https://upd.dev/openai/codex/issues/13733) | not checked here |
| Pi | its bash tool | runs until done: [the timeout is optional with no default](https://pi.dev/packages/@cad0p/pi-bash-timeout) | [delivered after the running tool calls finish, before the next model call](https://docs.openclaw.ai/concepts/queue-steering) |
| Claude Code | its Bash tool | [2 minute default timeout, up to 10 minutes on request; commands can also be run in the background](https://code.claude.com/docs/en/tools-reference) | not checked here |

The table was checked on 2026-12-20. These tools change quickly.

## Licence

MIT, see [LICENSE](LICENSE).
