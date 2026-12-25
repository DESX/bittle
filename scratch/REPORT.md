# Three agents built as a newcomer, 2026-12-24

On `bad09e5`. The agents: `ask` (questions about a folder), `cards` (a module, a widget, a saved `tone` setting), `long` (a job that outlives `kill -9`). `ask` and `cards` also ran with haiku through the claude command line (`claudecli`); `long` ran with the fake only. This folder is its own Go module, evidence rather than something to merge. `two`, `local` and `probe` reproduce the faults.

## Ten changes, worst first

All reproduced unless marked otherwise.

1. **`shell.Runner` without `Folder` writes into, and deletes from, the person's folder.** `shell.Local()` in a HOME holding `ctl/notes.txt` deleted that file (`rm -f "$D"/ctl/*`, runner.sh:96). A folder's own `bin/bittle` was overwritten. `ask` counted 6 files in a folder of 2, or 4 where some of the names existed. Fix, in `Runner` in shell.go: give an empty `Folder` a default in the function it returns, `if o.Folder == "" { o.Folder = fmt.Sprintf(".bittle/s%d", c.Session) }`, on a copy of `o`.
2. **Two sessions with one `Folder` kill each other's jobs.** `two`: session 1's job ends with exit code 137 when session 2 starts. `examples/chat` does it too: send "slow", start a second session and send to it; the first goes idle after 3 s. The examples history, shell and messaging teach a fixed `.bittle/1`. Fix: change 1, drop `Folder` from the examples, and write on the field: "Each session needs its own: a runner kills what an earlier one left in its folder. Default: .bittle/sN." Better still, refuse a folder a live runner holds.
3. **After a crash the model is told "Its output is empty" when it is not.** `long`, changed to print a line a second and killed after 5 s: `.bittle/s1/out/1.txt` held 5 lines. `lost` in host/record.go has size 0, and `result` in host/program.go reads that as empty. Fix in `result`: when the host stopped and `file` is set, say "What it wrote before that is in FILE." and only say "empty" when that is known.
4. **`<bittle-new-session>` can't start a session unless the app declares `run_context`.** Start answers `no setting "run_context" for a session (400)`; new-session.js:83 always sends it. Fix: show the hops and send the value only if the defaults page has that setting.
5. **A module can take over `done`, though ARCHITECTURE 3.2 says it never can.** `probe`: a module's `done` ran and the session never ended its task. Two modules with one word are accepted too; from the code, the first wins. Fix in `host.Open`: `module "cards": the command "done" is the host's` and `modules "messaging" and "mine" both have the command "chat"`.
6. **Nothing says how to write a module's record fields, and the error does not help.** `Session: "cards: [card],"` gives `unexpected character '[' (line 16, column 8)`, a line of a text the author never sees. I had to read messaging.go. Fix: name the module and quote the line in the error, and document on `Module.Session`: `"  cards: list(card),\n"`, with `Types: "object card {\n  title: str,\n  text: text,\n}\n"`.
7. **README has no way in for someone building an agent.** It runs `serve` and `term`, then lists modules. Fix: a section "Build your own agent" after the quick starts, with the 40 lines of `ask -fake`, and: "Start from examples/messaging for a program, examples/chat for a page, examples/settings for saved settings. `go doc github.com/desx/bittle/host` is the reference."
8. **No guide to a job that survives a restart.** The behaviour is good but only ARCHITECTURE mentions it. Fix, in README: "A restart ends running programs; the model is told, and asked what to do next. Reopen the same file with host.Open and the session goes on. Let a long job keep its place in a file, so running it again continues." Ship `long` as `examples/restart`.
9. **Taking a module away makes the file unopenable:** `bittle.sessions.messages is in the file's schema and can't be dropped`. Fix: "this record was made with a module that adds sessions.messages, which is not in Options.Modules; add it, or use a new file".
10. **A saved setting can't reach the prompt.** `Module.Prompt` is one fixed string, so `tone` needed a command, `bittle tone`, and the model a turn to call it. Fix: `PromptFor func(s *Session) string`, asked before each prompt; or document the command way.

## Smaller

* Each reader of messages repeats `Latest().Object(path)` and `Decode`. A `messaging.Read(h, e) (Message, error)` would do.
* The chat shows raw JSON for a missing session: `{"error":"no such session: 1"} (404)`. Its own `json` (chat.js:77) does not unpack `error` as client.js does.
* The browser tests need PLAYWRIGHT and CHROMIUM, and no document says how to get them.
* The default branch on GitHub, `main`, still describes the old two hosts and `bittle-min`, so `git clone` as README says gives another project until `kernel` is merged.

## Keep

* `go get` from outside works, with two modules in all. `ask` took one file and answered right with haiku the first time.
* The fake model with `More`: every agent was written without a model.
* The restart: after `kill -9` the job was ended, the model was told so plainly, and the count went on from 5 to 12 with none lost or repeated.
* A module's command, record list and event needed no wiring: `Session.Append` reached the page as an event, and `client.js` made the widget 12 lines.
* Settings: a declared enum gave an editor, a form field, checks and persistence.
* Clear errors for a missing Spec, Model or Runner, an enum's default and a misspelt built-in.
* guard: the one-time link and strict CSP cost about six lines and never got in the way.
