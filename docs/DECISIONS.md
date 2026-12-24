# Decisions

Where the plan was silent, the simplest thing that fits. Each can be changed.

## The loop

* Turn kinds have a sixth value, `compact`, for the turn that rewrites the session document.
* A watchdog turn's output is told to the model with the next prompt, whichever that is. If the engine restarts in between, that text is lost for the model (it is in the file).
* `done` or `blocked` in a check script is refused while the main script runs, unless the check killed it first.
* After a message arrives in a busy session, the watchdog timer starts again, as after any check.
* A check that times out is asked again at most three times; then the main script is left until its next limit.
* Cut output shows the first and the last half of the limit, with a line between them that names the file.
* A code fence around a whole reply is taken off before the checks.
* A reply that the endpoint cut off (length limit, or a stream without an end) is never run: half a script can be valid bash. It counts as trouble and is tried again.
* Messages of the user carry a secret word, so command output can't pass for the user. Other text has the word removed.
* `limits.bad_replies` (5) ends a run of replies that can't be run. `limits.turns` (0, no limit) ends long runs.
* Trouble: three quick retries, then the session stops, or waits if `retry.wait` is on. A missing login always waits for a login, since nothing else helps.
* An engine restart marks busy sessions idle, "interrupted". Nothing starts again by itself.
* The trigger for compaction acts before the next turn; a session that has just finished is compacted when it is used again.

## Scripts and run contexts

* One bash runs at the far end for as long as a session needs it. Nothing is installed there. A local one closes when the session goes idle, a remote one stays.
* Nothing in it waits for a timer: the end of a script and a command's answer are reported at once. A 0.15 s tick reads live output only.
* Background processes that a finished script left behind live on. A kill reaches everything the script started: first asked, after 3 seconds forced.
* The working directory must exist; empty means the home directory. The harness folder is made in it, with a `.gitignore` that hides it.
* An SSH hop after the first can't ask questions (batch mode): nobody could answer there.
* Run context answers are kept in memory if the person ticks the box, and are tried once; a refused one is dropped.
* Changing the context or working directory of a session takes effect when no script runs.

## Sessions, tasks, audits

* A new session stores only the settings that differ from the built-in defaults.
* A child starts from its parent's settings, not from the global defaults, and lies in the parent's virtual folder. On disk it is under the parent's folder if it runs in the same place, else its folder's name says whose child it is.
* An agent may choose only backend, model, effort, working directory and `compact_at` for a child, and can't change settings at all.
* An audit is a child session that does not count as one for the limits. It can't start sessions. Accepted and fixed are told quietly (the owner is not woken), returned wakes the owner.
* A task is audited at most `audit_rounds` (3) times. An audit without a verdict leaves the task `unaudited`.
* While an audit runs, a finished session shows `auditing`, and notifies when the audit is over.
* Search leaves settings out: the prompts in them match everything.

## Backends

* The `http` kind speaks chat completions with streaming. Other protocols are added as kinds.
* Credentials are in the engine's memory only. `key_env` names an environment variable instead.
* The fake backend is an ordinary kind with a pretend login. A message replaces whatever loop was under way. Broken replies come before anything else that was asked for.

## Widgets

* Light DOM, so the page's fonts and buttons apply. The widgets' own class names begin with `b-`.
* A table holds a window of 120 rows (opened chat rows: 30). The wheel moves in it exactly; the bar at the right stands for the whole list, so both kinds of scrolling exist.
* Column choices, widths and closed folders are kept in the browser, not in the trak file.
* Sorting and filtering happen in the engine, in the background, with the progress shown.
* Times on the timing strip are told in the line below it, not over it.
* A click picks a row, dragging selects text, a double click edits an editable cell.
* The tree reads all sessions at first and then only those that changed.

## Test rig

* Everything that waits uses the engine's clock, except limits that protect against a far end that does not answer.
* A scenario without `--file` works in a new temporary folder.
* `pace.bash` delays delivery, not the script: a paced script counts as running until its output was shown, so the watchdog sees it.
* `serve` listens on this machine only, since it has no access control.

## From the first test round

* After trouble a session does not try again by itself, also if the message was not delivered yet: the message goes out with the next one.
* Quiet messages, such as the news of an accepted audit, are not counted as waiting.
* The syntax check reads the script in a copy of the runner with `set -n`; `bash -n` runs only if that objects.
* In bash, the command is also a function that answers `start` at once; everything else goes to the program in the session's `bin`.
* A pixel of the timing strip shows the state with the largest share, and idle only if there was nothing else.
* While text is selected in a list that follows, the list stands still.

## The minimal harness (`cmd/bittle-min`, branch kernel)

* The host is in package `kernel`, as it has to be: the kernel's interface has only private names. `cmd/bittle-min` is one line. Linux and other Unix systems only, because of process groups.
* The commands are `bittle-done`, `bittle-ok`, `bittle-watchdog`, `bittle-kill` and `bittle-post`: links to the same binary. Plain `kill` and `watchdog` exist already.
* `bittle-done` (a job: I am finished) and `bittle-ok` (a watchdog program: let the job run) replace one command that meant both. Both are the kernel's `STOP`; where they are called sets `from_watchdog`. In the wrong kind of program each prints which one to use, fails, and the kernel hears nothing. There is no alias for the old name, so a session recorded before the change can still show it to the model, which then gets "command not found".
* The socket and the links are in a temporary folder, not in `.bittle`, because the path of a socket is limited to about 100 bytes. A harness killed by force leaves that small folder behind.
* A command from a program that has ended is refused, except `bittle-post`. `bittle-kill` outside a watchdog turn is refused with a hint.
* `inbox_empty` is false until a reply that answers the message has come; if the kernel drops that reply, the message counts as waiting again. Clearing it when the program starts was too late: the kernel decides on the job's first look before that, so every job started for a message got a look at the end of the grace (fixed 2026-12-24). Why: KERNEL-NOTES.md, 1.
* A message that went into a compaction prompt is put, word for word, after the notes in the new context, together with everything else that prompt told.
* In a prompt only the harness writes in the first column. Output, callbacks and notes are indented, so none of it can pass for a `user:` line.
* A reply cut off by a length limit, and a stream that breaks off, count as failed: half a program can be valid bash.
* A program is killed when its output file passes 100 GB, or while less than 10 GB is free on the disk of the output. 100 GB lets real work through, such as a big build log; the floor keeps a full disk from reaching other people, whatever the limit. Both are flags; the tests set small values. The size is checked every 50 ms, so a fast writer gets a little past it.
* The same program sent again with no user line, idle or end of a watchdog chain in between: the model is told the third time; the fifth time it is not run and the session is stopped with an ABORT, which the model is told about. Five failed requests in a row end the same way. A reply longer than 256 KB (`-max-reply`) counts as failed. All of this is the host's: the kernel's text is unchanged.
* Kills are polite first and by force after one second, for the whole process group.
* The notes are in `.bittle/turnover-N.md`, one for each session, since one `turnover.md` would be overwritten by the others.
* Output is in `.bittle/<name of the trak file>-output/`, next to the script that made it.
* The key is taken out of the environment of programs, and replaced in all that is recorded, shown or sent to the model. The environment's key is sent to OpenRouter's address only; with another `-base-url` it must come from `-env-file`. Two gaps: a program that prints the key itself has it in its output file, and a program that looks for it can find it, in the harness's `/proc` entry or in the file given with `-env-file`. Only a separate account or a container prevents that.
* A harness that starts again kills jobs that outlived the last one, since it can't follow them. Sessions that were busy go on by themselves, as the kernel is meant to.
* After the end of the input the harness leaves when all sessions are idle, so it can be used in a pipe.
* A background session "asks something" if the last line it printed ends with a question mark. There is no other sign.
* One harness for one trak file; trak's lock sees to it.
* Terminal output that comes faster than it can be shown is skipped, with the name of the file.
* README.md names other tools because the task asks for that table. Rule 7 of the plan holds everywhere else.
* The watchdog prompt ends with one example, `echo "It goes on."; bittle-ok`. Without it the 4B test model called `bittle-done` in watchdog turns (STATUS.md).
* The system prompt's text on ending a task stays short. A longer one, when there was one command for both meanings, made the 14B test model kill jobs it should have left alone (STATUS.md).

## guard

* Over budget: 221 lines of code (272 with comments) against 120. The one-time login links (about 45 lines with `LinkPath`), the full header set, the checks of `Options` and the private token file came from its hostile review; the token file for the cli is another 35.
* The login link carries a one-time code, never the token: a link left in a browser's history, autocomplete or a synced profile is worth nothing once used, and an unused one ends after `LinkLife` (24 hours). At most 64 unused links are kept. The cookie and the bearer token are the token itself, so the cli and a browser that is already in need no code.
* `LinkPath` gives a new link to a POST with the bearer token, so a cli can let the person into a new browser without a restart.
* `Sec-Fetch-Site: same-site` is refused like `cross-site`: a tunnel's page on `a.localhost` is same-site with `localhost` and would carry the Strict cookie. The one exception is the login link opened as a top-level navigation, from a page anywhere: it spends a code and sets the cookie, and nothing else.
* The cookie is named after the port (`bittle_7717`), and every cookie of that name is tried, since browsers send a host's cookies to all its ports and a page on another port can set one that comes first.
* `Cache-Control: no-store` is the default for every answer; a handler can set its own for what may be cached.
* A token given in `Options` needs at least 22 letters and digits (128 bits as base62), so it fits a cookie unchanged.

## secret

* Over budget: about 600 Go lines with comments (500 without), against 350. ask.go's 249 had no host-key replacement (`AskReplaceKey`, `ChangedKey`, `SSHOptions`: 113), no peer check (61) and no HTTP side (75); what is left is ask.go's job with the fixes. Nothing seemed worth cutting.
* A token serves one secret question, and before it at most one host-key question, since ssh asks about an unknown key and then for the password in one process. So a login that asks two secrets (a password, then a code) fails; `SSHOptions` sets `NumberOfPasswordPrompts=1` to match. A refusal, a cancel, a timeout (5 minutes) or `done` voids the token.
* The answer is the raw body of `POST /answer?id=`, not JSON, so it lands in one byte slice that is zeroed after use. A POST needs `X-Bittle: 1`.
* The widget imports nothing and asks for the list every second; web's new `client.js` doesn't exist yet. A page can call its `load()` on the events of `Options.Events`.
* `AskReplaceKey` removes ssh-keygen's `known_hosts.old`, which holds the old key.

## tunnel

* Over its budget: about 610 lines of Go without comments or blank lines, 720 with them, against 500. The rest of the contract made it so: one-time login codes, the far end's own cookies tracked by name, the `Sec-Fetch-Site` check, and the cookie rewrite that frames need. Trimming further would cut a check or readability.
* Cookies are `SameSite=None; Secure`, not Strict: in Chromium a Strict or Lax cookie is neither set nor sent in the application's frame, which is another site (SECURITY.md).
* Its Host and Origin checks are its own, a few lines: guard's are written for one application on one address, and tunnel's are for many origins at once.

## The table widget (`widgets/table.js`)

* `sort` is a column's name, or `-name` for the other way round, as the old views had it. A column sorts only if the endpoint says `sortable: true`. An optional `priority` per column says which go first on a narrow screen (the default is the column's place); `time` cells are milliseconds since 1970 or a date string. Every row is one height (`--bittle-row`), so the table can place any row without measuring; past 8,000,000 px the spacer is squeezed, so a million rows still reach their end.

## host

* Lines: 1,698 Go lines without tests, blank lines and comments (2,049 with them), against 1,800. The record's schema text in `record.go` is about 90 of them.
* Each task of the loop writes one trak group: whatever it appends, an event, what the event caused and the kernel's state after it, survives a crash whole or not at all. That was simpler than choosing groups by hand, and it closes every window between two appends. The cost is a `Together` per task; a piece of a reply and a piece of output append nothing and skip it.
* Events are told only after their group is written, so a subscriber that reads the record on an event finds the item. A group that can't be written stops the sessions it wrote to (state `broken`): what is in memory no longer matches the record.
* `Check`, `Started`, `Events` and `Options.Spec` stay on the loop. Moving them off would need a reply for every one of them posted back, and their order would no longer follow the record's. They are documented as quick and never waiting, which is true of every module planned: messaging's `Check` reads the first line of a reply, its `Started` appends one item, settings builds a `Spec` from values in memory. A module whose hook needs I/O starts a goroutine. `Check` must not append, since it runs inside a group and trak's writer would wait for that group.
* The runner's calls are the ones that can hang (an SSH dial, a far end that doesn't answer), so they all run off the loop: making the runner, `Run`, `Kill`, `Close`. A program is recorded when it is given to the runner; the file of its output follows as its own list once the runner has started it, so a crash in between leaves no gap in the numbering.
* Subscribers: a queue of 4096 events each, and a subscriber that falls behind is cut off with one `lost` event rather than slowing the host or dropping events silently in the middle. A UI that gets `lost` subscribes again and reads the record.
* `Limits.Kill` (10 s) is how long a killed request or program has to end before the host reports it ended. Requests are numbered: a reply that comes after the host gave up on its request, or after another was sent, is ignored.
* While a program waits at the gate, `InboxEmpty` says yes. Otherwise a message made the kernel ask for a look at once after each look the host answered, in a loop that filled the record. When the gate lets the program run, a waiting message is delivered again as `INBOX`; when it says no, the next prompt carries it anyway.
* The kernel's state is written only when it changed and never for a piece of a reply. Its schema gives every field a default, which trak leaves out (trak E33), so an item holds only what is set: about 44 bytes of names instead of 280. A full state per item, not a list of changes, so resume reads only the last one.
* Open reads only what resume needs: the last kernel state and event, the replies back to the last notes and the prompts they answer, what came after the last prompt (`List.After`), and the programs back to the last job before the last prompt. A watchdog program never runs across a prompt, since the kernel asks the model only while none runs. On 10 sessions of 2,000 turns Open takes 14 ms, against 820 ms to read every item.
* A `Spec` without a `Model` or a `Runner` is refused, at start and at load.
* With `Limits.Same` at 3 or less the stop comes first; the warning is for the third program only when the stop is later.
