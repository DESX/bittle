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
