# Sophie / Bittle / trak: master plan

Owner: Joel. Captured from a voice planning session on 2026-12-19. This is the source of truth for the three build agents. Where it is silent, pick the simplest thing that fits and write the decision in your repo's docs/DECISIONS.md.

## 0. Working rules (read first)

1. Move fast. Write the whole thing start to finish. Do not build it up test by test.
2. Checks allowed: compile, vet, syntax and type checks, and tests that finish in a few seconds. If a check takes more than about 5 seconds, do not run it. No end-to-end runs, no operational tests, no long suites, no benchmarks. That comes later, with Joel.
3. When the code is written, audit it by reading: go through this plan line by line against the code, fix gaps, repeat. Stop when, as far as you can tell by reading, it is complete and would work. Then write docs/STATUS.md: what is done, what you are unsure of, what was left out and why.
4. Git: commit locally, small commits, on a branch named plateau-1. Never push. Never touch a remote. (trak: branch off the current trak-1.2 state.)
5. Stay in your own repo. Read the other two; do not edit them. If you need something from upstream, write it in your docs/NEEDS.md.
6. Interface first. Your first commit is docs/INTERFACE.md: the API you will deliver to the repo above you. Downstream agents code against that file, and re-read it before the final audit.
7. Never use the name of any other harness or product in code or docs. The names are trak, Bittle and Sophie only.
8. Go, standard library where possible, minimal dependencies. Single static binary. Must build for Linux and Windows.

## 1. The split

* trak: append-only, event-sourced store. Go library (plus the existing JS reader and viewer). Knows nothing about agents.
* Bittle: the engine. A Go library plus a small command-line tool. It owns the bash loop, sessions, tasks, audits, run contexts, child sessions, and a set of optional UI widgets. It is not an application and has no UI of its own. Uses trak.
* Sophie: the application. One binary, a thin shell over Bittle: configuration, login methods, and a web page assembled from Bittle widgets. If something feels like engine logic, it belongs in Bittle.
* Zero-config start: run the binary on Linux or Windows, it prints a URL (localhost by default), open it. Defaults make it usable at once. Whatever cannot be defaulted (model endpoint, credentials) is set in the web UI.
* The per-session harness folder name is a Bittle config value. Sophie sets it to .sophie.

## 2. trak

State today: trak 1.2 in ~/repos/trak, Go in go/, JS in js/, a viewer, SPEC.md, docs/. Read SPEC.md and docs/ first; several items below may already exist. Report in STATUS.md which were already there.

1. Lists with removal. An element can be removed from the current state of a list; the history keeps it forever. First use: hiding a session from the session list. No true deletion in plateau 1.
2. One annotation for a history-tracked unit. A versioned document (settings: only the latest matters) and a log (turns: every entry matters) are the same thing to trak. One annotation in the schema covers both.
3. Type syntax. The schema is a tree; some nodes carry a wrapper type, in the spirit of C++ templates but with parentheses, for example list(session). One consistent syntax everywhere, clean and readable. OPEN: Joel wants to review this. Put the proposed grammar with examples at the top of INTERFACE.md and mark it for review.
4. Less metadata. The current format carries too much. Slim it while staying human-readable and easy to follow by eye.
5. Speed target is user and agent speed (a person types, an agent answers), not network streaming. What must be fast is reading: open anywhere in a long history at once (a scrollbar over a million rows jumps straight there), follow the tail live, and read the state as of any past time.
6. Built-in defaults in the schema, so a fresh file is usable with no configuration.
7. Settings change on the fly. A change is an append; anything subscribed sees it immediately.
8. One global file holds all sessions and settings. An application opens one file at a time.
9. Text search over a file. A brute-force scan is fine at these sizes.

## 3. Bittle: the engine

### 3.1 The loop

Everything the model writes is run as bash. Everything it gets back is the output. Joel's messages are the only instructions; the rest of the context is command output.

* Ending a turn: the agent reports complete or blocked by calling a Bittle command. In plain chat this stays a single turn; do not add a confirmation turn.
* Watchdog turns: turns the harness starts on its own while a session is working. A user message that arrives while the session is busy is delivered as an early watchdog turn; if the session is idle it wakes it.
* Compaction: one shot. The agent rewrites the whole session document in a single heredoc ending with a marker line. The next context starts from that document alone. If the marker is missing, one retry.
* Watchdog timing and the compaction trigger: see section 7.

### 3.2 Command output

* The full output of every bash command is always written to a file in the session's harness folder, with a short name (timestamp or short hash).
* Only a capped number of bytes is given to the model. Defaults: 20000 for normal turns, 1000 for watchdog turns. Both configurable.
* When output is cut, the text given to the model says so and names the file, so the agent can grep it.

### 3.3 Tasks and audits

* The agent decides when something is a task. It calls a Bittle command to start one; that creates a task document it can write to freely.
* It calls another command to declare the task complete, stating what was done and why it is complete.
* Optional setting: on task completion, run an audit in a fresh, clean context. The auditor reads the task document and the work, and either accepts, sends it back with what to fix, or fixes it itself.
* This is the answer to premature "complete": chat stays cheap, anything that matters is a task and gets audited.

### 3.4 Command line

Every operation a person can do in the UI has a Bittle command, usable from bash. Sessions may use them only if enabled, each ability opt-in: start sessions, search other sessions.

### 3.5 Child sessions

* A child is a normal session with two extra fields: its parent, and notify-on-idle pointed at the parent.
* The notification reaches the parent exactly like a chat message (3.1).
* Limits: a configurable number of children, and a depth cap. Default: children cannot start their own children.
* Children sit in a sub-folder of the parent's folder (or carry a clear mark) and show in the session list like any other session, so Joel can open and inspect them.

### 3.6 Notify on idle

Per session: when it stops for any reason, notify. Targets: the person (operating-system notification through the browser) or another session. Always visible in the UI when set.

### 3.7 Run context (plateau 1)

* Where the bash runs. Set at session start: local, an SSH target, a Docker container, or a chain of hops (typical: Windows host, into Linux, into a dev container).
* The harness folder and the output files live where the shell runs, so the agent can grep them.
* Nothing automatic: every hop is something the user chose. Credential caching is optional and the UI says exactly where a credential is kept.
* Restoring a session whose context needs a login asks for it.

### 3.8 Settings

* Global settings and per-session settings, all in trak, all changeable while running.
* Global settings contain the default session settings. A new session starts from those defaults and can be edited.
* Features are opt-in.

### 3.9 Model backends

* More than one backend can be connected at once. Bittle supplies the login tooling; the methods are the application's.
* Use the streaming endpoint where there is one, so byte counts can tick live.

### 3.10 Plateau 2 (design for, do not build)

Port forwarding per session (open a remote web UI locally, optionally as a tab in the session), and a live terminal view of the running shell.

## 4. Bittle widgets

Plain web components with no build step if possible, served from the Go binary, usable one at a time by any application.

* Table: the core widget; almost everything is this over a trak view. Sort, filter, search. A gear at top right to choose and order columns. One scrollbar that spans the whole data set from first row to last, however long, with no load-more; dragging it jumps there at once. Sticks to the bottom while rows are appended, releases when scrolled up. Editable fields edit in place, read-only fields do not. Text selects and copies cleanly by click and drag. Consider a second, fine-grained scroll for local movement.
* Status bar: a one-row table with the same gear.
* Timing strip, settings editor (schema-driven, with Apply), login panel, time-warp bar: see section 5.
* One shared colour scheme for event types, used by chat and by the timing strip.
* Never block copy and paste. No hover pop-ups that cover the screen.

## 5. Sophie: the UI

* Top bar: application name and version on the left. On the right, one status per model backend (click opens its login panel), and at the far right the connection status between page and server, with automatic reconnect. The time-warp control also lives here.
* Left pane: global state, mainly sessions. Full height, resizable, can be dragged shut and back. Two tabs: a tree view and a table view. Folders are virtual: a session has a path field, nothing on disk. The table can be limited to one folder. Name and path are editable. Delete hides (2.1).
* Centre, top to bottom: session status bar (live fields such as generating, waiting on network, running bash), timing strip, then tabs: Chat, Full log, Settings.
* Bottom: text entry, height adjustable. Send, Stop, and a notify-when-idle checkbox.
* Timing strip: coloured bars over time for each state (generating, waiting, running bash, watchdog, idle). Mouse wheel scrolls; wheel with a modifier zooms.
* Chat tab: a table. Turn number and turn type in small text at the left; the content in a coloured rounded block. Every turn is its own row, watchdog turns included, and watchdog turns are indented under the turn that started them, with time since start. Live byte counters: bytes received from the model, bytes produced by bash. Each row has an arrow that opens a size-limited scrolling box with the full text (live while running); a second step opens it fully.
* Full log: everything sent to the model, everything it returned, all bash output. Prefer making this the chat table with rows expanded over a separate giant scroll. Searchable.
* Settings tab: the schema-driven editor over the session's settings.
* Time warp: drag a bar back through history and the whole UI shows that moment. Read-only while in the past, copying still works. This is how a hidden session is found again.
* Login panel: choose method, enter credentials, see current status. If a key is held for automatic re-login it is kept in page memory only (gone on refresh) and the panel says it is stored.

## 6. Open items for Joel

1. Section 7 was rebuilt from the November design: confirm it, especially the points marked (assumed).
2. trak type syntax (2.3): review the proposal in trak's INTERFACE.md.
3. Remotes: trak currently points at GitHub; all three are to go to GitLab. Joel will create them. Agents never push.

## 7. The loop in detail (this replaces the GAP note in 3.1)

Restated from Joel's November design. Points marked (assumed) are my fill-ins; keep them configurable.

* Each model session opens with the base prompt from settings. User messages are marked as user; prompts the harness writes are marked as automated, and the base prompt tells the model to give user messages priority.
* Every reply is a bash script. The harness checks it with bash -n. The script must begin with the start call: a watchdog level (1 to 4) and a one-line summary of what it is about to do. A reply that fails either check is not run; the failure goes back to the model as the result.
* Bittle puts helper commands in the shell: start, chat (a line shown in the chat window; any number per script), done and blocked (end the run with a message), task start and task complete (3.3), and the session commands (3.4). The command prefix is application config.
* Approval mode, per session, changeable live: each script waits for the user to approve, edit or reject it before it runs. Off by default.
* Watchdog. Launching a script starts a timer chosen by its level. Defaults 10 s, 30 s, 2 min, 4 min, all in settings. If the script is still running at the limit, the harness sends the watchdog prompt into the same model session (same context): how long it has run, check on it. The reply is a short check script that runs beside the main one and may kill it.
* The check script has its own hard limit (default: the level 1 limit). Past it, the check is killed and a timeout prompt returns whatever output there was and asks for a shorter check.
* After a check, the timer starts again for the main script (assumed), so a long script gets a series of watchdog turns.
* When the main script ends or is killed, its output goes back as the next normal prompt.
* Turn kinds: user, auto, watchdog, timeout, resume.
* Compaction trigger: after a reply, if the context tokens used are over the compact_at setting. It is crossed after the fact, so the default leaves margin. The harness sends the compaction prompt; the reply is the one-shot rewrite of the session document (3.1). A new model session then starts from the base prompt plus that document, as a resume turn.
* The session document holds only what cannot be found again with bash: what is going on, decisions, tips. Anything on disk stays on disk.
* Backend trouble (quota block, expired login) is a visible state, with optional wait and retry.

## 8. trak: change only what is needed (this governs section 2)

* First commit is docs/ASSESSMENT.md: every item in section 2, and everything Bittle needs from trak, marked met or not met, with the evidence. If trak 1.2 already meets a need, leave it alone. No rewrites for their own sake.
* The other side of that rule: no living with rough edges. If something is awkward or slow for Bittle, fix it properly in trak; do not work around it in Bittle.
* Known issue 1: the file header is too big. Slim it.
* Known issue 2: the structure that makes going back in history quick carries too much baggage. Wanted: open the state as of any past time fast, with a small, sparse structure (for example occasional checkpoints, or an index that can be rebuilt from the log). Put the proposal in INTERFACE.md with the cost in bytes per thousand events.
* If the file format changes: bump the version, keep reading 1.2 files or supply a converter, and change SPEC, Go, JS and the viewer together.

## 9. Test rig (Bittle builds it, Sophie exposes it)

The build agents write this but do not run it beyond compiling (rule 0.2). It is for Joel's testing afterwards.

* Fake model backend, built in, no login, no network. It is the default backend, so a first run works with nothing configured.
* Bash put between bash tags in the user's message is returned as the model's reply, with the start call added. So Joel types the script he wants "the model" to write.
* Directives in the message drive everything else: repeat N (N automatic turns of small scripts, for building long sessions fast), sleep (to trip the watchdog), output N bytes (to test truncation), reply delay and streaming rate (to test live counters), and failure modes: bad syntax, missing start call, missing compaction marker, never calls done, quota block, login expiry.
* Fake token counts with a settable tokens-per-turn, so compaction happens after a handful of turns.
* Scenario files: a plain text list of steps, run from the command line, repeatable.
* Generator: a command that writes a trak file directly, with N sessions of M turns (a million rows in seconds), no loop involved. For testing tables, scrolling, search and time warp at size.
* One clock. Every timer goes through an injectable clock with a time-scale setting, so a 4 minute watchdog can fire in milliseconds.
* Record and replay: the model replies of any real session, read back from the trak file, can be served again as a backend.
* Remote without a remote: SSH to localhost and a local container count as run contexts for testing.

### 9.1 Update from Joel (2026-12-19, after the first version)

1. The fake backend is just another model connector: to the engine and to Sophie it must look exactly like a real one, and the trak records it produces must be structurally identical to a real session.
2. Loop with variation: one prompt can ask for N turns where each turn runs a variation of the script, with a turn counter available to the script and a way to cycle through several scripts, and with real side effects such as creating directories and files.
3. At full speed 1000 turns must run close to instantly, so no artificial waits anywhere in the engine path.
4. A pacing control, changeable live in settings: slow the fake model output to a chosen characters per second so it streams character by character, and a matching way to pace bash output, so live byte counters and live views can be watched.
5. The session tree view belongs in Bittle's widgets, not in Sophie. Sophie's agent wrote one in its repo; Bittle takes it over as a widget and lists it in docs/INTERFACE.md.
