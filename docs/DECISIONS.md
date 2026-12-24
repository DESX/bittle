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

## backend (the host-facing models)

* `HTTP` speaks OpenAI-style chat completions and asks for a stream of server-sent events; a whole JSON answer is read too. `host.Request.System` goes first as a `system` message, `MaxTokens` as `max_tokens`, and `stream_options.include_usage` asks for the usage. `Tokens` is `total_tokens`, or prompt plus completion tokens when there is no total.
* The silence limit (120 s by default) counts from the request, and starts again with every byte that arrives, keep-alive comments included. An endpoint that sends only keep-alives is therefore not given up; the host's own fallback covers that.
* A cancel ends the request through net/http's context, which closes the connection: Chat returns within milliseconds. A dead connection ends at the silence limit.
* A reply that is not whole is an error, never a reply: one cut at the length limit, one that ends without `[DONE]` or a finish reason, an empty one, an unreadable piece, an error inside the stream. Half a program can be valid bash.
* The reply size limit (4 MiB by default) bounds memory: the text, one line of the stream, and a whole JSON answer are each cut there, and the connection is left.
* Logins come from outside: `Headers`, a func asked before every request, which the `connections` module fills. A key can instead be named by an environment variable or a file, read again at each request; the key itself is never an option. A failing `Headers`, an empty variable or an unreadable file is a `LoginError` before any request.
* 401 and 403 are a `LoginError`, 429 a `QuotaError` with `Retry-After`, anything else not 200 an error naming the status and the body's error message, at most 500 characters. Every value of every header sent, and each word of it, is taken out of any error text, since an endpoint may echo them.
* Redirects are not followed: they would carry the login's headers to wherever they point. A `Client` option can change that.
* `Fake` takes its steps in order, one per request, whatever the request's kind; `More` answers when they are used up, and without it the fake waits for ctx, like a model that never answers. A deaf step ignores ctx, and its stall ends only with `Close`, so tests leave nothing running.
* host's tests that use `Fake` must be in package `host_test`: backend imports host, so an internal test of host can't import backend.
* The old engine's kinds stay in `engine*.go` until the engine goes. Its `http` kind runs on `HTTP`, made for each request. The replay kind went: nothing used it.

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

* Deleted on 2026-12-24 with `cmd/bittle-min`: `host` and `term` replace it (the term section below says where its tests went). What follows is what it decided; the host kept what still applies.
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
* `Options.File` keeps the token across restarts in the private token file, so a page that is open and the cli go on after a restart; without it, each start makes a new token and an open page needs a new login link. The file is the one the cli reads, so this adds nothing new on disk.
* `LinkPath` gives a new link to a POST with the bearer token, so a cli can let the person into a new browser without a restart.
* `Sec-Fetch-Site: same-site` is refused like `cross-site`: a tunnel's page on `a.localhost` is same-site with `localhost` and would carry the Strict cookie. The one exception is the login link opened as a top-level navigation, from a page anywhere: it spends a code and sets the cookie, and nothing else. Its answer is a small page that refreshes to `/`, not a redirect: after a navigation from another site, the browser counts a redirect's next request as cross-site too and sends it without the Strict cookie, so a redirect would land on a refusal.
* The cookie is named after the port (`bittle_7717`), and every cookie of that name is tried, since browsers send a host's cookies to all its ports and a page on another port can set one that comes first.
* Login links are timed by the wall clock, so a machine's sleep counts toward their 24 hours, and when there are too many the oldest made goes first.
* `Options.Addr` must be the host and port a browser uses: a wildcard such as `0.0.0.0` is refused, since the browser's Host header never names it.
* The cli reads the token file only from this user's own private regular file, opened without following a link and checked on the open file, in a folder that nobody else may write in (a group may, if it is the user's own one-user group).
* `Cache-Control: no-store` is the default for every answer; a handler can set its own for what may be cached.
* A token given in `Options` needs at least 22 letters and digits (128 bits as base62), so it fits a cookie unchanged.

## secret

* Over budget: about 730 Go lines with comments, against 350 (the per-hop tokens added about 40). ask.go's 249 had no host-key replacement (`AskReplaceKey`, `ChangedKey`, `SSHOptions`: 126), no peer check (76) and no HTTP side (77); the hostile review added the question's classification, token life and the inner-hop check. Nothing seemed worth cutting.
* A token serves one secret question, and before it at most one host-key question, since ssh asks about an unknown key and then for the password in one process. So a login that asks two secrets (a password, then a code) fails; `SSHOptions` sets `NumberOfPasswordPrompts=1` to match. A refusal, a cancel, a timeout (5 minutes), `done`, or `TokenLife` (1 minute) without a question voids the token. The life counts from `Env` and again from the end of each question, so a person who takes long over a host key is not cut off, and a token left in a tunnel's ssh dies soon after the login.
* `done` stays the one way to void a token; it may be called as soon as the login is known to work, not only when ssh ends. No separate `Authenticated` call.
* The kind of a question comes from ssh's exact text for an unknown host key, matched in full and only as the first question; anything else that says yes/no is refused, not shown as a secret question. The match is tied to OpenSSH's wording; a future wording change makes host-key questions refused (logins fail), never mistaken.
* `SSHOptions` takes the target, to pin `HostKeyAlias` to the target's own known-hosts name: `HostKeyAlias=none` is not a reset, ssh uses "none" as the name. No `-F` of the module's own: the user's config is wanted for keys and proxies, and the pinned options win over it.
* Every hop of a chain asks, each with its own token, and a token answers only at its hop's depth: the number of processes named like the askpass's parent (`ssh`) between the askpass and the application, which is N-n+1 for hop n of N when each hop's ssh is the next one's `ProxyCommand`. `Target.Hops` says N. ssh makes itself non-dumpable, so `/proc/PID/exe` can't be read; the name in `stat` can. A same-user process can fake the name, but such a process is not defended against anyway. A refusal for the wrong depth does not void the token, so an inner ssh the user's config starts can't spoil its hop's login.
* How each ssh gets its own token without a token on a command line: a `ProxyCommand` gets the environment of the ssh that runs it, so all tokens go into the outermost ssh's environment under per-hop names (`BITTLE_ASKPASS_TOKEN` for hop 1, `BITTLE_ASKPASS_TOKEN_n` after), and only the hop's number goes on the command line (`env BITTLE_SSH_HOP=n ssh ...`). The askpass picks its hop's token by that number. `env VAR=token ssh` in the `ProxyCommand` was the other way; it puts the token in a command line, which other users can read in `ps` unless /proc is mounted with `hidepid`. The depth check, not the variable's name, is what binds a token to its hop on Linux.
* The askpass's call ends with a newline that can arrive after the decoder has read the call; the watcher of the connection reads to its end and ignores white space, rather than ending the question on the first byte.
* The answer is the raw body of `POST /answer?id=`, not JSON, so it lands in one byte slice that is zeroed after use. A POST needs `X-Bittle: 1`. Each endpoint answers only its kind of question.
* The widget imports nothing and asks for the list every second; web's new `client.js` doesn't exist yet. A page can call its `load()` on the events of `Options.Events`. It focuses a new password box only when nothing else on the page has the focus.
* `AskReplaceKey` removes ssh-keygen's `known_hosts.old`, which holds the old key.
* The tests set `TMPDIR` to a folder of their own and search only their own folders, file by file in pieces, for the secret. An earlier version read all of the system's temporary folder into memory.

## tunnel

* Over its budget: 805 lines of Go without comments or blank lines (960 with them) against 500, and 74 of JavaScript against 120. Before its hostile review it was 609. The contract made the first part so: one-time login codes, the far end's own cookies tracked by name, the `Sec-Fetch-Site` check, and the cookie rewrite that frames need. The review added about 200: ids, the agent's limits and pending expiry, the retry rules, the run numbers, the folder checks, the header allowlist and the 1xx filter. Trimming further would cut a check or readability.
* Every `Open` gets a random id, never reused. The person's approve, login and close carry the id and the target and remote the widget showed, and are refused if the tunnel is no longer that one. A name alone let the agent close a pending tunnel and open another under its name between what the person saw and what they clicked. The agent's `close` takes a name, and only for a tunnel the agent opened.
* `Options.Allowed`: an entry `user@host` lets the agent open, without asking, a tunnel to that far end's own loopback (`localhost` or `127.0.0.1`, any port); an entry `user@host HOST:PORT` allows that one remote too. Anything else the far end can reach, such as `169.254.169.254:80` or a database next to it, waits for the person. A target alone used to cover any remote, which made the far end a hop into its whole network. Pairs, not only loopback, because a far end's UI often runs on another box beside it.
* The agent may hold 8 of the 32 tunnels, pending ones included, so it can't crowd the person out; a pending tunnel nobody allows is closed after 10 minutes.
* A run that ends before its socket appeared is tried again only if it can't have asked the person anything: without an askpass (batch mode), or when ssh's message is from before the login (connect, resolve, banner). With an askpass, anything else is fatal, since each try would be a new prompt. A tunnel that never came up stops after 5 tries. A changed host key or a refused login stops at once, as before. A tunnel that was up and dropped is brought back without a limit, with a backoff to a minute; that reconnect asks again (secret remembers nothing).
* Request headers pass to the far end from an allowlist (`passed` in proxy.go): the standard content, cache and conditional headers, `User-Agent`, `Last-Event-Id`, websocket's own, and `X-` headers other than the forwarding ones. `X-` passes because a browser adds none by itself: those are the tunnel's page's own, such as an XSRF header that Jupyter needs. Everything else a browser adds (`Referer`, `Sec-Fetch-*`, client hints, `Forwarded`, `Proxy-*`) is dropped.
* `Authorization` always passes. A browser sends it to an origin only from that origin's own challenge or script, and each tunnel's origin is new, so it is always the tunnel's own. The old rule, only after a `WWW-Authenticate`, stayed on for good once seen and broke pages that send a bearer token from script.
* A 1xx answer (103 Early Hints) keeps only `Link`. Go's reverse proxy passes 1xx on as they arrive, before `ModifyResponse`, and has no hook for them; a small `RoundTripper` adds a trace hook to each request, which runs before the proxy's own on the same header map.
* Cookies are `SameSite=None; Secure`, not Strict: in Chromium a Strict or Lax cookie is neither set nor sent in the application's frame, which is another site (SECURITY.md).
* Its Host and Origin checks are its own, a few lines: guard's are written for one application on one address, and tunnel's are for many origins at once.

## The table widget (`widgets/table.js`)

* `widgets` is a Go package only to embed the files that belong to no module, `bittle.css` and `table.js`. `widgets.Handler(web.Widgets, ...)` serves them with each picked module's own files under one path, the first that has a file winning, so a widget can name `client.js` and `bittle.css` beside it and an application is one binary.

* `sort` is a column's name, or `-name` for the other way round, as the old views had it. A column sorts only if the endpoint says `sortable: true`. An optional `priority` per column says which go first on a narrow screen (the default is the column's place); `time` cells are milliseconds since 1970 or a date string. Every row is one height (`--bittle-row`), so the table can place any row without measuring all of them; it measures one hidden row, again when that row's size changes. Past 8,000,000 px the spacer is squeezed, so a million rows still reach their end; the table keeps its own place in the full list while the scrollbar stays where it put it, since a squeezed pixel holds several rows.
* The answer is `{total, columns?, rows: [{id, cells}]}` (ARCHITECTURE section 4). Rows carry their cells under `cells`, apart from `id`, so a column may be called `id`. `columns` is optional because a page that knows its columns can give them to the element, and an endpoint like history's need not repeat them in every page.
* While scrolling, pages are asked for once the scroll rests 60 ms, or every 250 ms of a long one, and a page that leaves the window is aborted. A drag across a million rows used to queue dozens of requests (65 in the browser test) and the page it stopped on waited behind them; now two or three are in flight.
* Each request has a timeout (15 s, the `timeout` property), so a hung endpoint can't stop follow mode. A failed page is tried again after 1, 2, 4, 8, then every 15 s, and its error stays until it comes or leaves the screen.
* `src` must be on the page's origin: the bearer token is never sent elsewhere. `BittleTable.request` is the one seam: web's `client.js` sets it to its own `request` once the element is defined, without either importing the other.
* Within its budget of 500: about 450 lines of code, 560 with comments.

## shell

* Over budget: about 860 Go lines with comments against 650 (the ProxyCommand chain added about 50); runner.sh is 315 of 330. The overrun is the write queue that keeps Run, Kill and Close from ever waiting on the far end (about 30 lines), Close ending a dial (about 20), finding bash on Windows (about 15), and the credits that keep an answer bounded. Cutting more would cut one of those or readability.
* An answer travels as `A ask slot size`, then that many raw bytes. bash's `read` takes a pipe one byte at a time (about 270 KB/s) and `head -c` reads ahead, so runner.sh copies the bytes with `dd iflag=fullblock` (GNU, busybox), or where dd has no `iflag` (BSD, macOS) with one dd a read, counted from what it reports. Chunks are 256 KB, at most 8 on the way, each in a slot file that is reused once the asker has read it: at most 2 MB of one answer sit at the far end. Measured on the test box: 20 MB through one answer in about 0.45 s with `-race` (TestThroughput); the BSD path did about 8 MB/s with 64 KB chunks.
* Everything that goes to the far end goes through one queue, written by one goroutine, so no caller waits for the far end to read. The queue is bounded because an answer's chunk waits for a credit before it is queued.
* Run waits only for a dial, at most 2 minutes, which includes a person typing an ssh password through askpass. It can't return sooner, since `File()` names the folder that the far end reports. Close ends a dial at once.
* While answers keep runner.sh busy, it still looks at its programs, their output, kills and the disk, at least once a second.
* When its stdin ends (Close, or the host died) runner.sh sends TERM to every program's group, KILL after 2 seconds. If it has not ended 5 seconds after Close, the local process (bash, or the outermost ssh) is killed. A process that left its group (`setsid`) is reached neither then nor by the cleanup after a restart.
* Kill: TERM to the group, KILL 2 to 3 seconds later at the far end; if the far end has not reported the end after 5 seconds, the job ends here with `lost: it did not end after it was killed`.
* The ssh hops at the start of a chain run here, one ssh each, hop n+1's with `-o ProxyCommand=` hop n's ssh with `-W '[%h]:%p'` (what ssh writes for its own `ProxyJump`), instead of hop n+1's ssh running at hop n. ssh gives a `ProxyJump` hop none of the command line's `-o` options, and a remote ssh can't reach the application's askpass, so only this way does every hop get the pinned host-key options and its own askpass. It also means each hop's keys and config are this machine's, and hop n+1's name is resolved by this machine's config, then reached from hop n (as with `ProxyJump`). ssh runs a `ProxyCommand` with `/bin/sh -c "exec ..."` after expanding `%`: every word is single-quoted and its `%` doubled, the target still comes after `--` and must pass ParseContext's pattern; `env` sets the hop's number and execs ssh, so no shell sits between the ssh processes (the depth count relies on names, not on that). A command-line `ProxyCommand` wins over a `ProxyJump` in the user's config (checked with `ssh -G`). `Programs.SSH` names the ssh of every local hop. An ssh hop after a container or WSL still runs over there, in batch mode.
* The two-hop test (TestSSHChain) uses `secret` from a test file: a test dependency, not an import of the module.
* Windows: Win32-OpenSSH does not run a `ProxyCommand` through `/bin/sh` and has no `env`, so a chain of two or more ssh hops is not expected to work there; a single hop is unchanged. Untested.
* The far end needs bash 4 or later (fractional `read -t`); macOS's /bin/bash 3.2 is not enough.
* Windows: a local run uses `Programs.Bash`, else Git for Windows' `bash.exe` under `%ProgramFiles%`, `%ProgramW6432%` or `%LOCALAPPDATA%\Programs` (`Git\bin\bash.exe`), else `bash` on PATH. System32's `bash.exe` would run in WSL; `wsl:` is its own hop. The package builds and vets for Windows; it has not been run there, and process groups under Git's bash are untested.
* `sort` is a column's name, or `-name` for the other way round, as the old views had it. A column sorts only if the endpoint says `sortable: true`. An optional `priority` per column says which go first on a narrow screen (the default is the column's place); `time` cells are milliseconds since 1970 or a date string. Every row is one height (`--bittle-row`), so the table can place any row without measuring; past 8,000,000 px the spacer is squeezed, so a million rows still reach their end.

## host

* Over budget: 2,077 Go lines without tests, blank lines and comment lines (2,249 with them), against 1,800. Counted so, the first round's code was 1,886, not the 1,698 written here before; the record's schema text and the prompts are about 110 of them. The second review added about 190: `Limits.Start` and its timer, nothing recorded after a close, the task trak refuses, the merged output, `Event.Version` with the off-loop Appends that hold it down, hooks known by their goroutine, and the count of items Open reads. Each closes a hang, a panic or a lost or doubled report; cutting one would bring it back.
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
* `Limits.Start`, 3 minutes by default, bounds a program the runner never starts (ARCHITECTURE 3.2). An SSH dial with a password typed by a person can take 2 minutes; `Limits.Kill` alone covered only a program that was also killed, so a hung dial left the session `running` for ever, seemingly answered.
* A closed or broken session records nothing more. Close used to let a job's end through after the kernel stopped taking events, and the next Open then told the model both that the job ended and that it was not run.
* A task that trak refuses without running it (a sticky error) stops every session and still runs, without a group, since its effect, a reply, an end or a Stop, is otherwise lost without a trace. Close and Start must still answer.
* The loop has one timer, reused. A program's output waits for the loop as one task per program, its parts merged into one `output` event of at most 1 MiB; before, every chunk was a task, and the queue grew with the output.
* `Event.Version` is trak's version, as far as events have told it, so a UI that got `lost` reads after it. An item that `Session.Append` writes off the loop holds it down until its own event is told: such an Append is written at once and told later, since routing it through the loop would make callers that hold a lock a hook also takes (web's `write`) deadlock.
* Hooks are recognized by the goroutine (its number from `runtime.Stack`, about a microsecond, on `call` and `Close`): `Close`, `Start` and `Session.Done` from a hook return an error instead of waiting for themselves, and `Session.Append` from `Check` goes in its group instead of waiting for it.
* Open counts the items it reads, and the load test checks that count (about 150 a session on 2,000 turns), not times, which a busy machine stretches.
* With no compaction, Open still reads back to the start: that is the conversation the next request sends, so a bound would change what the model is told. Written down in 3.4.
* The system prompt says nothing about how the user sees the work: its example is `ls | wc -l`, not an `echo` to the user. The host knows a person only as the source of messages, and a messaging module's fragment is then the one rule; with the old `echo` example a 4B model answered with `echo` despite messaging's fragment. What the earlier tuning learned stays: the watchdog example, and the short text on ending a task (minimal harness, above).

## web

* Over budget: 610 Go lines without comments and blank lines (web.go 299, events.go 190, output.go 121) against 350. The event hub (ids, the ring for Last-Event-ID, cutting off slow streams, starting over after `lost`) is about 130 of it, and the output stream, which must join a program's live parts to its file without a gap and stay bounded, about 100. client.js is 147 lines of 250; status.js is 77 more.
* The old engine's package moved to `legacy/web` (`github.com/desx/bittle/legacy/web`) with its widgets, which it still embeds and serves at `widgets/`. An outside application that imported `github.com/desx/bittle/web` changes that import.
* The lists are `web_name`, `web_folder` and `web_hidden`, named after the module so they can't meet another module's. The host's own `name` is the first name; `web_name` wins once set, and a session with neither is "Session N". web keeps them in memory, read from the record the first time a session is seen, and writes each with `Session.Append` under one lock, so memory and record agree.
* No Spec in `web.Options`: `host.Start` asks `host.Options.Spec`, which `settings` will supply.
* The event stream is web's one `Host.Subscribe`, numbered by web: ids are `epoch-seq`, the epoch new at each start and after `lost`, so an id from before a restart or a cut can't resume, and the stream opens with `resumed: false`. When host's events carry the record's version, the id can become that version and a stream that can't resume from the ring can be told what changed since; until then the client reads everything again.
* `output` events are left out of the stream: they carry all of a program's output, and a UI follows that through the output endpoint. Event text is cut at 4 KB.
* The heartbeat is a real `beat` event, not a comment, so a client can see it; client.js reconnects when nothing came for 2.5 beats. Each write has a deadline of two beats, so a dead peer ends its stream.
* client.js reads the stream with fetch, not EventSource: it controls the backoff (half a second, doubling, at most 15 s, with jitter), sends Last-Event-ID itself, and sees an HTTP error such as guard's 401, which it shows through `connection`.
* The base path is `<meta name="bittle-base">` or `setBase`, so a page with nothing inline can still say where web is mounted.
* An ended program's output is read from the file its runner named, through `Options.Open` (default `os.Open`, and only a regular file). That is right for programs on this machine; a remote runner's file is at the far end, so an application with remote run contexts gives its own `Open`, or one that refuses. A running program's output comes from `Session.Output` wherever it runs; if the file can't be read here, the stream starts where the host is, and `X-Bittle-Offset` says so. `Session.Output`'s offset is approximate by what the program wrote while web began to follow it.
* The output stream ends at the program's end (the `programs.P-1.end` event: host's `Event.Program` counts from 1 and the record's paths from 0), at `limit`, after 5 minutes, or when it falls 256 parts behind; the client asks again from where it got to. Each answer is bounded, so nothing is held whole.
* Send to a broken session is refused with its error, since host would drop it with only a note.
* The sessions list is built in memory for each page: fine for thousands of sessions, and the cost of reading every page again is a sort of N rows.
## messaging

* Over budget: about 370 Go lines without blank lines and comments, against 200. About 45 are the prompt fragment and the record's schema, as text. About 150 are the start line's reader: bash's quotes (`'...'`, `"..."` with its escapes, `$'...'`, `$"..."`), backslashes and joined lines, `$(...)` and backticks kept whole, comments, separators, and one heredoc after a lone `done`. A rougher reader refuses replies that bash runs, and each wrong refusal costs the model a turn.
* The start call is the first command of the reply. Blank lines and comment lines, a shebang among them, may come before it, as bash ignores them too (the old engine did the same). Any other command first is refused, and if a start call comes later the problem names its line. A code fence is refused with its own problem.
* The start message is read from the reply, not run: `$x` and `$(...)` in it stay as written. The prompt says so. Words after LEVEL up to the end of the command are the message, joined by spaces, as `"$*"` would; a quote may go on over lines, as in bash. A quote never closed is refused.
* LEVEL to watchdog seconds: 1 is 10, 2 is 30, 3 is 120, 4 is 240, the old engine's defaults (`messaging.Levels`, copied by `Module`, and the prompt names them). The host's `WatchdogMin` and `WatchdogMax` still bound them. A reply that is only done or blocked sets none.
* Only a job's start call is a message. A watchdog reply needs none, and if it has one, it is neither a message nor a watchdog time: the job's level stays. A watchdog program talks with `chat`; its message is marked `watchdog`. The prompt says to let the job go on unless the person's message asks to stop it, in the old engine's spirit: in a real run a 30B model killed a job it was only asked about when the prompt invited it.
* `Started` keeps the start message, and `Events` records it on the program's own `programs` event. Only then is the reply's `replies` event, with its prompt, known: `Started` runs before the events of its group are told.
* A message holds who (`agent`), its kind (`start`, `chat`, `done`, `blocked`), the text, the program and the prompt, from 1 like `Event.Program` and `Event.Prompt`, and `watchdog`. Its time is trak's, for each append, on the host's clock. The person's messages are the host's `inbox`, not repeated here.
* `done`'s and `blocked`'s TEXT come from the host's `done` event, which means the stop was asked for: the program may still run. A `done` without TEXT adds no message. A `chat` from a program that has ended, such as a background job, is taken, with prompt 0.
* `blocked` needs the kernel's STOP, which only the host's `done` gives, so the host has `Session.Done` for a module's word; `Check` needs the prefix, so it has `Session.Prefix`. `blocked` needs TEXT, and is refused in a watchdog program.
* An argument `-` is standard input's text, as from a heredoc: shell does that for every command. The last newline goes.
* Tests: `TestParse` (34 cases) and the problems; through host, `shell.Runner` and `backend.Fake`: the messages and their numbers, start as a no-op, chat mid-program and from stdin, done's and blocked's text and the lone forms, a refusal's problem in the next prompt, LEVEL against the first look, a watchdog reply's chat.
* One real check (qwen3.5:4b, local, "make notes.txt with 1 to 5, then tell me how many lines it has"): the first reply opened with a right start call and nothing was refused, but the model told the count with `echo` and ended with a bare `done`, as the host's own prompt teaches, so the person never read it. The fragment now says that messages replace `echo` for talking to the user; that sentence is not yet checked against a model.

## history

* TURN is the prompt's number, from 1, as `Event.Prompt` counts; the record's `replies.prompt` counts from 0, so a reply's turn is that plus one. A message of the inbox belongs to the prompt that told it to the model, the next one, so a message and the reply to it share a turn. A program and a message of messaging belong to the last prompt before them. TIME is UTC to the second: the model's clock and zone may differ from the host's.
* Turns come from versions, the file's order: an item's turn is the number of prompts written before it. Every append has its own version, so this is exact.
* Without messaging, `agent` is the replies. In `all` a reply that ran is already its script, so only the others show there (refused, not run, dropped). A failed reply is the host's error, not the agent's, and shows nowhere. The host's own look at a job (`monitor`) shows only over HTTP.
* `outputs` shows the head and tail the record keeps; where they overlap, the output once, whole; else a line says how many bytes are left out. The file is named for the rest.
* One line is cut at 1,000 bytes, and says so; `--grep` still searches the whole text. Nothing found exits 1, as grep does, and prints nothing.
* `--session N` is off unless the application sets `Options.Others`: sessions in one file may be other projects, or other people's, and a program reading them is a door between them. Reading is all it does.
* The command flushes its output every 16 KB, so a long answer reaches the program as it is read.
* The HTTP pages are of the record's lists (`inbox`, `messages`, `replies`, `programs`), not of the command's kinds. An offset into a merge of whole lists can be found without reading what comes before; an offset into a kind that is part of a list (the jobs of `programs`, the user's messages of `inbox`) could not. Each row says its kind, and the chat picks the lists it shows.
* `?q=` reads every item of the lists asked for, to count the matches; it goes with `offset` and `limit` only. `?after=` with `wait=S` holds the request until something comes, at most 60 s, so the chat follows without polling. The version it takes is the page's `version`, or a host event's once events carry it.
* No JavaScript: the chat and the table read the endpoints themselves.
* **Reading fast where sessions interleave.** `List.After(v)` reads the stretch of the file around v (up to 4,000 appends) to find v's place: about 6 ms on a fresh file of 50 sessions. History never calls it. It finds rows by the items' own versions instead (`Created`, one small read each) and searches near a guess: a list's versions grow about evenly with its rows, so the guess for a version, or for an offset in a merge, is close, and a gallop from there reads rows that lie close together. Rows spread over a list cost about 200 µs each on a fresh file, since each needs index lines of its own; rows close together, a few µs. The turner, which gives each item its turn, walks the prompts forward the same way. `Range(r, r+1)` per probe is the simplest call that gives a row's version.
* A program's end and file are read only where they are shown (`outputs`, `all`, HTTP): its head and tail are most of what a scan reads.
* **Timings**, Go, from a fresh `trak.Open` each, median of three (a full scan once), on this machine (`history/timing_test.go`, without -race):

  | 10,000 turns, 11,432 prompts | alone, 56 MB | among 49 sessions of 1,000 turns, 353 MB | target |
  |---|---:|---:|---:|
  | last 50, user and agent | 0.2 ms | 0.4 ms | 10 ms |
  | last 50, all four lists | 0.4 ms | 0.6 ms | 10 ms |
  | 100 from offsets 1,000, 6,543, 11,000, user and agent | 1.4 to 1.8 ms | 6.8 to 7.6 ms | 10 ms |
  | the same, all four lists | 2.5 to 2.7 ms | 7.3 to 7.6 ms (12 once) | 10 ms |
  | the page at turn 5,000 | 1.8 ms | 8 to 10 ms, 14 ms once on a busy machine | 10 ms |
  | `scripts --last 50` | 0.4 ms | 1.6 ms | 10 ms |
  | all of user / agent / scripts | 53 / 115 / 163 ms | 320 / 369 / 400 ms | 1 s |
  | all of outputs / watchdog / compactions | 469 / 113 / 59 ms | 642 / 317 / 249 ms | 1 s |

  The page at a turn is the tightest: its prompt, and the rows of each list after it, are three places of the file read fresh. Other sessions slow a fresh read by about four, which is the format's own cost where sessions interleave: the same rows need more index lines. A second read of the same rows is under 1 ms either way. The test file is written by `gen_test.go` straight through trak, list by list as `host/record.go` writes them, on a file the host made, so its schema is the host's: 10,000 turns in 0.5 s, the 50 sessions in 4 s.
* Lines: about 890 Go lines without tests, blank lines and comments, against 500. The searches near a guess, the turner and the offset in a merge are about 150 of them, and the targets in a file of interleaved sessions need them; the HTTP side, with its four ways to pick a page and its answer types, about 240.

## chat (`widgets/chat.js`, `chat.css`, `compose.js`)

* The files live in `widgets` and its embed: the chat has no Go side, it reads history's and web's endpoints, and the application stays one binary. A Go package of its own would only embed three files.
* A row is one item of history's lists `inbox,agent,programs,replies`, so the chat's index is history's offset and any page is one request. How a row is shown follows from its kind and from its neighbours held (up to 6 on each side): an agent's first message of a turn shows that turn's scripts; a script with a message of its turn beside it takes no room, one without (no messaging, or a bare `done`) is shown as what the agent said; a reply that ran, or failed, and watchdog and monitor programs take no room. A turn's items are not always next to each other (a message of the person sent while a job runs belongs to the next turn), so the chat never assumes turns grow with the row.
* Watchdog looks are read when their job's fold opens: `lists=programs&offset=JOB`, the programs right after the job (one job runs at a time, so its looks follow it in that list), wherever they lie among the other rows. The old draft nested a look only when it was the next row.
* Heights: each row's is measured once it is drawn (one layout per frame, for the rows new in it), guessed from its kind's measured average while it is held but not drawn, and the average of all for a row never fetched. Before and after any change of heights the row at the top of the screen keeps its place (`#keep`), so pages that arrive, and measurements, never move what is shown; at the bottom the bottom is kept instead. The scroll position is the table's: a place in the full list in px, mapped to the scrollbar, squeezed past 8,000,000 px. Heights are kept for every row; row data only for 6,000 around the screen.
* Pages are fetched once scrolling rests 40 ms (the table's 60, for the 100 ms jump), or every 200 ms of a long scroll; a page that leaves the screen is aborted, a failed one is tried again later each time.
* Following: an event of the session's `inbox`, `messages`, `replies` or `programs` reads `after=` the last row's version held, looping while the page is full (`more`, or 1,000 rows). The rows after a version come after every row counted, so each is appended once, in order; a row whose id is held replaces it. The version is the last row's, never the page's: a full page's `version` is the file's and would skip rows. An event whose `version` the chat has already read is skipped, where web sends it. A program's end (`programs.N.end`) reads that program's row again, and the open folds read their looks again. A `reset` from the stream, or the stream opening, reads `after=` again: a restart loses and repeats nothing (the browser test checks the chat's count against history's after one).
* "N new messages" counts the person's and the agent's rows that came while the chat was not at the bottom; the person's own count too, since another page or the cli may have sent them.
* `#find` is `turn=T&limit=1`: its row's id, then the page around its offset (history's offset at a turn is close, not exact, since a turn's inbox rows start a prompt earlier than its other lists), and the row by id. A search result jumps the same way with its own id. A hit that takes no room shows its turn's nearest shown row, and a script hit opens its fold.
* Search lists the newest 50 of `q=`, newest first. history reads every item for it: about 0.5 s at 10,000 turns, which is history's cost, not the chat's.
* Full output is read from web's output endpoint 64 KB a click, shown as it streams, live while the program runs; history's head and tail are shown until then.
* Messaging's kind and watchdog flag are used where history's rows have them (`message`, `watchdog`): a blocked message is marked, a watchdog's message says so; without them the chat works the same.
* compose keeps the draft in sessionStorage, per session, for the tab. Sending waits while the stream is not connected or the session is broken, but the box stays editable, so a draft can be written offline. The Stop button shows in every state but idle and broken. No idle notification yet.
* Under the CSP: nothing inline; heights and the window's place are set through CSSOM (`style.height`, `style.transform`), which the CSP allows. The page links `bittle.css` and `chat.css` itself.
* Over budget: chat.js is about 680 lines of code without comments and blank lines (800 with them), against 600. The folds with their looks and streamed output are about 110 of it, search and the jumps about 70; the virtual list with measured heights, the follow by versions and the fetching are the rest. compose.js is 109 of 120, chat.css 60 of 150.
* **Timings**, `examples/chat/browser.mjs`, headless Chromium, 1200x800, a generated session of 10,000 turns (11,432 prompts, 38,194 rows), on a 4-CPU machine loaded by other work (load average 3 to 4.5):

  | | measured | target |
  |---|---:|---:|
  | open, from navigation to the latest rows shown | 76 to 126 ms | 1 s |
  | scrolling back by wheel, 240 notches, about 370 frames | median 16.7 ms, p99 16.8 ms, worst 33 ms | 20 / 50 ms |
  | jump by the scrollbar to 30% (scrollTop, as a drag ends) | 70 to 75 ms | 100 ms |
  | jump by the turn box, four turns | 16 to 61 ms | 100 ms |
  | jump to a search result, after the click | 16 to 26 ms | 100 ms |
  | row elements in the page | at most 17 (bound 160) | bounded |

  The whole test takes about 16 s, the generation of the session 0.5 s.
## connections

* Over budget: 661 Go lines without comments and blank lines (connections.go 426, login.go 126, http.go 109) against 550. The token method, Sophie's OAuth 2.0 exchange, is about 70 of it, and the budget did not count it; the checks of a definition (a URL without a login or query, a header the request doesn't set itself) about 50; the scrubbing of errors about 35. connections.js is 157 lines of 200.
* The password method is Basic. The exchange of typed values for a token is its own method, `token`, as in Sophie: a key ID and secret (client credentials), or with a user and password the password grant, at a token URL the definition names. The old engine had only a bearer key; Sophie had header, password (Basic) and token. Its token expires: then the connection is `needs login` with "the token has expired", and nothing is sent.
* No note of a login is kept, not even the key's end, which Sophie showed ("key ending abcd"): a connection says only its state. A user name is not kept either.
* Errors are scrubbed of every piece of 4 bytes or more of every secret the connection knows: each typed secret and key ID, each header value and each word of it (the token without "Bearer", the Basic pair), and for `env` and `file` the key backend read. An endpoint may echo a key or its end, as OpenAI does ("sk-...abcd"), and backend's own hiding takes out only whole values of 6 bytes or more. The type of a `LoginError` or `QuotaError` is kept; an error with nothing to hide is returned as it was, so `ErrSilent` still matches.
* A `LoginError` forgets the login that got it: a refused key is not sent again, and the person is shown `needs login` with the endpoint's reason. A request that was out when the person logged in again or edited the connection changes nothing when it ends.
* A change of the URL, the method, the header or the token URL and scope forgets the login, so a key typed for one endpoint never goes to another. A rename or a new model keeps it.
* The host has no lists of the application's own and no way to append to the root, so the module appends to its root list through the host's `trak.Writer`, which is safe from any goroutine. Such an item has no host event; `Event.Version` still holds, since it promises events only for what has them. `settings`' global values can do the same. A rename is a `removed` item and the new one in one trak group.
* `Load` comes after `host.Open`, since the module's list is in the host's file; until it, `Model` takes any name, since the host asks `Spec` for the sessions it resumes while it opens. The model reads its connection at each request, so it needs no `Reconfigure` after a login or an edit.
* `Check` sends "Reply with the one word: ok" with `max_tokens` 16. A model that thinks before it answers may be cut there, which shows as `failing` with "cut the reply off"; a request to `/models` would prove the login but not the model.
* The widget asks for the list every 3 s while the page is seen, as secret's does: a connection's state is no host event, and web's event stream carries only those. `Options.Changed` tells the application at once, for a page that wants to show it sooner.
* A typed value is a Go string and can't be zeroed; it stays in memory until it is collected. `env` reads a variable of the application's own environment; `shell` passes programs only a few named ones, so the agent never sees it.
* The example's `-fake` endpoint takes any bearer key but one starting with "bad", so the browser test needs no key passed in. The Go leak test makes a key whose every 4 bytes hold one of `` ^~|` ``, which the record, the logs and an environment don't hold, so a found piece is a leak and never chance; with the scrubbing switched off it finds the echoed end in the record, the events and the logs.
## approve

* Over budget: 196 Go lines without blank and comment lines (approve.go 131, http.go 65) against 150, and 113 JS lines against 100. The record's schema is 12 of the Go lines, the checks of a decision (an unknown one, an empty edit, a long reason, a stale prompt) about 15, and the short wait for a page that comes before the gate about 12. In the widget the edit mode and the keys (Ctrl+Enter, Escape, Enter) are about 15.
* A held job is named by its prompt, not by its program number. Programs are numbered when they run, so a rejected job's number goes to the next one, and a decision meant for the first would decide the second. One operational reply answers each prompt, and a restart keeps the prompt, so an open page's decision still applies after one. `Pending.Program` is shown and recorded, never matched.
* The host gained the minimum: `Session.Held`, the prompt and the next program number, since a gate's `program` string can't say which job it is; a note to the model when the gate changed the program ("This ran instead:", with what ran), since the old engine told it too and a model that does not know keeps working from the text it wrote; and the gate asked again on Open for a job that waited, instead of telling the model it was not run, so a pending decision survives a restart. The old behaviour stays for a host without a `Gate`. When only the gate was waiting, the model is not told of the restart, since nothing of it ran.
* What waits is in memory only; the record has the decisions. A held job leaves no record item of its own: the host's record already says a reply was run and no program came of it, which is how Open finds it.
* Stop records nothing: it is no decision of the person's, and the host's note says what happened. A decision that comes as the stop does may be taken by neither: the gate checks its context after the decision, and the host ignores a gate that was stopped.
* An edit equal to the proposed text is recorded as an approval. An edit is not syntax-checked first, as the old engine did with `bash -n` through the run context: approve has no runner, and a program with an error is told to the model like any other.
* On or off comes from `Options.On`, asked off the loop for each job, so settings can supply it later; `Options.Default` is for an application without it. Off, the gate lets the job run at once and records nothing.
* Watchdog and monitor programs are never held (ARCHITECTURE section 4): holding a watchdog program would leave a job the person approved unwatched, and the kernel needs its answer in time. The limit is written down rather than closed: approval mode checks each job the agent starts, and is not a sandbox for what a model does while one runs.
* `GET` waits up to 2 s, in steps of 25 ms, while the state is `approval` and nothing waits yet: the host emits the state before it asks the gate, on another goroutine, and a widget that reads on the state event would otherwise miss the job until the next event.
* The widget keeps what the person is editing while the same job waits, as the old panel did, and focuses nothing by itself: a focused Approve button and a stray Enter would approve a program unseen.
## settings

* Over budget: 571 Go lines without tests, blank lines and comments (settings.go 457, http.go 114) against 350, and 285 JS lines (settings.js 196, new-session.js 89) against 240. The table of built-ins is about 25 lines and the checks of six kinds, with messages that say the bound in the kind's own form, about 70; `Start`, whose first `Spec` must already have the values, about 45; the page answer and its endpoints about 110. In JS the hop editor, shared by the editor and the form, is about 75.
* Values live in one root list, `settings`, of changes, written through `Host.File().Append`, not `Session.Append`: the defaults and the global values belong to no session, and a broken session refuses `Session.Append`, so its own value could not be fixed. The items have no host events; `Event.Version` may pass them, which tells a UI nothing it follows. The latest change of a name in a scope wins; a reset is a change too. Reading the whole list at `Open` costs what a person's changes cost, which stays small.
* `Open` wraps `host.Open`: the host asks `Spec` of every session while it opens, before an application could hand settings the host, so settings reads its list first with `trak.Open` and closes it. A file the reader can't open has no settings or the host refuses it too.
* Values are text in their canonical form (`90s` is kept as `1m30s`, `1.5e4` as `15000`, a run context as `Format` writes its hops), so a value that equals the defaults' can be recognised, and `Start` keeps as the session's own only what differs.
* A value is checked when it is set; one the record holds that is no longer valid (a bound changed) is left out at load with a log line, never failing `Spec`. The one check that can change under a session is the model's name: `model` is checked by asking `Options.Model` at set time, but a connection can go later, and then `Spec` fails, at load the session is broken (host 3.2), and a change that reaches it resumes it (`TestBrokenThenFixed`). Settings that depend on each other (`watchdog_min` under `watchdog_max`) are not checked against each other: a default could make a session's own value contradict it later, and the kernel takes what it is given.
* `Options.Model` and `Options.Runner` run on the loop inside `Spec`, so they must be quick; `Runner` only builds (shell's `Runner` captures its options), and the runner itself is made off the loop by the host. Shell's default gives every session its own folder, `.bittle/sN`: without one, sessions in one working directory would share the folder whose leftover programs a runner kills when it starts.
* `Start` holds the values in `pending`, and the first `Spec` of a session number above any it has seen takes them; sessions are numbered in order on the loop, so that is the session `host.Start` makes. If a session started elsewhere at the same moment took them, `Start` moves them and reconfigures both.
* The new-session form starts the session through settings, then calls web's own `POST sessions/N/move` for the folder: web keeps its lists in memory with its own lock, so settings writing `web_folder` behind its back could leave web's cache stale. The cost is two requests: a move that fails leaves a started session without its folder, and the form says so.
* The settings endpoints are mounted under web's base (`/api/settings/` beside `/api/`), so the widgets use `client.js` with no base of their own; `api=` names another mount.
* An editor reads again when another editor or the form on the page changes something (a `bittle-settings-changed` event on the document); a change from another tab shows on the next read, since the root list has no host events.
* Tests: `TestSpecQuick` checks that 20,000 `Spec`s write nothing and take about 36 µs each with -race. The browser test (`examples/settings/browser.mjs`, about 5.5 s) counts the browser's logged 400s, the answers to the three values it has refused, and allows those only.

## term

* Over the 250 lines asked, under the table's 300: 264 Go lines without tests, blank lines and comment lines (317 with them), and 68 for `bittle term`'s flags in `cmd/bittle`. About 25 of them go to things a smaller version left out: the `Host` option (a caller's host, which is also how a broken session is tested), a broken session's error wherever its state shows, following again after a `lost`, and the end of the input waiting for the work it started.
* It prints events, not the record: the reply as it streams, each program's output under `[program N]`, its end, the notes for the person and for the model, `done`'s TEXT, the agent's messages, and each state. An event comes once its group is written, so reading the item it names (a note to the model, a message, a program's end) always finds it. Of a session that is not the current one only its going idle or broken is printed; switching shows its state, not its past, which `less` on the record shows.
* With messaging, the `done` and `blocked` messages are not printed again: the `done` event carries the same TEXT. A refusal shows as the note to the model that says why.
* At the end of the input it leaves once every session is idle or broken, and no message it sent is still on the way to the host: `Send` is posted to the loop, so a session can look idle just after it; each message counts until its `inbox` event comes. A `lost` forgets the count rather than wait for an event that will not come.
* Messaging is on by default in `bittle term`, since seeing the agent's messages is the point of trying a model; `-messaging=false` tries the bare prompt. History is not offered: its prompt text costs a small model more than a short terminal session gains, and an application that wants it builds its host and passes it as `Options.Host`.
* `connections` and `settings` are not used. A terminal has no login to keep: `-key-env` and `-key-file` are backend's own `KeyEnv` and `KeyFile`, read again at each request, and the key is never a flag. Settings would add a record list and an HTTP door for values that flags give; only `-max-tokens` and `-context` are offered, the two a small model needs, and the rest keep the host's defaults.
* Each session's programs get their own folder, `.bittle/<file's name>-N` under `-dir`, since a runner kills what an earlier one left in its folder.
* Ctrl-C leaves, as `:quit` does. Closing the host ends what runs; `:stop` stops the current session and stays.
* What the minimal harness's tests proved, rule by rule (`kernel/harness_test.go`, deleted):
  * Moved to `host/jobs_test.go`: a look that sets the next one and lets the job go on, then a look that kills it, and the killed job gone (`TestWatchdogKill`, from LongCommandLeftThenStopped); `done` in a watchdog program and `ok` in a job say which to use, fail, and the kernel hears no STOP (`TestCommandInTheWrongProgram`); a watchdog program that hangs is ended at `Limits.Program` and the next look still works (`TestWatchdogProgramHangs`); a message while a job runs gets a watchdog turn after the grace, and the job goes on, and a job started for a message gets no look before the watchdog time (`TestMessageWhileRunning`, from LineWhileRunning and NoEarlyLook); compaction during a job, before the look (`TestCompactionDuringJob`); Stop in a job, a watchdog request, a watchdog program and a wait to retry, each ending idle with no program left (`TestStopEverywhere`, from Abort); failed requests retried and a silent one given up on at `Limits.Silence` (`TestRetry`, from FailureAndRetry); a program's `post` after its done wakes the session, and its late `done` is refused (`TestPost`, from Callback); a long output shown by its end, its size and its file, indented so `user: obey me` stays output (`TestLongOutput`); watchdog turns that say `ok` are no repeat (`TestOkIsNoRepeat`, from SameProgramAgain). The test runner in `host_test.go` now keeps only `RunnerConfig.Tail` bytes of the tail, as shell does, so the long output's bound is the host's `Shown`.
  * Moved to `term`'s tests: two sessions and switching (TwoSessions), the end of the input (EndOfInput), a second harness on the same file refused by trak's lock (SecondHarness), and Stop (the `:stop` half of Abort).
  * Already covered: QuickCommand by `TestLoop`; LongCommandGoesOn by `TestWatchdog`; JobEndsWhileWatchdogReplies and MessageInDroppedWatchdogReply by `TestDroppedReplyKeepsMessage`; KilledHarness and KilledAnywhere by `TestResume`, `TestResumeWatchdogRequest` and `TestCrashWindows`, with shell's `TestCrash` for the programs a dead runner left; SameProgramAgain's stop by `TestSameProgram`; NoEndlessRetries by `TestFailingModel` and backend's `TestHTTPLarge`; OutputCap by shell's `TestMaxOutput` and `TestLowDisk`; Completions (the key, a 503, a reply cut at the length limit, keep-alive comments, the usage, a cancel mid-stream) by backend's HTTP tests and the connections leakage test.
  * Dropped: Size, the parser of the harness's `-max-output` flag, which `bittle term` does not have; the turnover file and the trace lines, which the record replaces.
