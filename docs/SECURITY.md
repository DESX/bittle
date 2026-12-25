# Security

What Bittle's modules protect, and what they don't. The design is in [ARCHITECTURE.md](ARCHITECTURE.md), sections 1.5 and 7. Each module that handles a secret or an untrusted page has its own section here, written after its hostile review: guard, secret, tunnel with frame, and connections.

## The stance

- Everything listens on loopback. The person's HTTP always needs a token, since the agent's own programs can reach loopback.
- The agent acts only through prefix commands. No command approves, accepts or answers anything that is meant for the person.
- A secret typed for SSH goes to the waiting ssh process and nowhere else.
- An untrusted page is served from its own host name, port and token, never from the application's origin.

## Not protected against

- **A process of the same user.** That includes the agent's own programs on a local run context, which can read memory, ptrace ssh, or read the browser's storage.
- **Prompt text from a hostile remote side.**
- **A person who types a secret into the chat** or into a proxied page.
- **Swap and core dumps.**
- **A browser that doesn't resolve `*.localhost` to loopback.**
- **A remote host that is already compromised.**

## guard

Guard has had a hostile review (2026-12-24); its findings are fixed or listed here.

**What it does.** Every request needs the token: in the cookie, set by a one-time login link, or as a bearer token. The Host must be the application's own address or a loopback name with its port, which stops DNS rebinding. A write or a websocket needs the exact own Origin, or the bearer token and no Origin (the cli). `Sec-Fetch-Site` other than `same-origin` or `none` is refused. A tunnel's page on `t-X.localhost` is cross-site with the application on `127.0.0.1` or `localhost` in Chromium and Firefox (each `*.localhost` name is a site of its own), so it gets nothing; `same-site` is refused too, for a page on a name that is same-site with the application's. Every answer, refusals too, carries the CSP (`frame-ancestors 'none'`, `frame-src` only for the origins the application names), `X-Frame-Options: DENY`, `nosniff`, `no-referrer`, `no-store`, `Cross-Origin-Opener-Policy` and `Cross-Origin-Resource-Policy: same-origin`. Guard logs nothing.

**Not protected against:**

- **The token file, for the agent's own programs.** On a local run context a program of the agent runs as the person, so it can read the token file and act through the person's door. Guard can't tell them apart: only a run context of its own (another user, a container, a remote host) keeps the agent out. Applications should say so.
- **A server of another local user on the same host name.** Browsers send a host's cookies to every port, so the person's browser sends the guard cookie, which is the token, to any server on `127.0.0.1` or `localhost` that the person opens. Serving the application on a name of its own, as tunnel does, would close this; it is not done yet.
- **Browsers without `Sec-Fetch-Site`** (older ones). There, a tunnel page could load the application's pages as images or scripts, and a cookie that goes with it (such a browser may not keep SameSite either) would be sent; `Cross-Origin-Resource-Policy` blocks the answers in browsers that know it.
- **Windows file modes.** The token file's mode means nothing on Windows; the folder's access list, normally the user's own profile, is what keeps it private. On Unix the cli refuses a token file that is not the user's own, private, regular file.
- **A login link that is read before it is used**, such as from the terminal's scrollback. It is good until used or for 24 hours.
- **Whoever holds the token can make login links.** `LinkPath` gives a new link to a POST with the bearer token; anything that can read the token file can therefore log a browser in, which it could do with the token anyway.
- **Another local user logging the person out.** A page on another port of the same host can set a cookie of guard's name and so overwrite the person's; the person then needs a new login link. Only a host name of the application's own would stop this.
- **`Options.CSP` can loosen the page.** Guard's own `frame-src`, `frame-ancestors`, `object-src`, `base-uri` and `form-action` come first and win, but a `script-src` or `style-src` the application appends replaces the `default-src 'self'` fallback for scripts or styles. An application should append only what it needs, such as `style-src 'self' 'unsafe-inline'`.

## secret

Secret has had two hostile reviews (2026-12-24); their findings are fixed or listed here. The second one stole a password: a program in the session read the tokens from ssh's environment in `/proc` and asked with them. Tokens are now bound to the ssh process.

**The path of a value.** The person types it into the widget, which sends it in one `POST` to `secret`'s handler (behind guard) and empties the box at once. The handler reads it into one byte slice and hands that to the waiting question, which writes it to the askpass process over the unix socket and zeroes it. The askpass process reads it into a fixed buffer, writes it to its stdout, which is ssh's pipe, and zeroes the buffer. It is never in a log, an event, the list of questions, an error text, a command line, the environment or a file. Nothing is remembered: each ask is new. A test sends a known secret through a fake ssh and through a real ssh login (a user-level sshd on loopback, a key with a passphrase) and searches the logs, the events, the environment, ssh's stderr, sshd's log and the test's own folders (its `TMPDIR` too) for it. The widget works under guard's CSP: it has no inline script or style, and talks only to its own origin.

**Who may ask.** The socket is mode 0600 in a fresh folder of mode 0700, so another user can't connect. Each ssh gets its own token, 256 random bits, which serves one secret question, and before it at most one host-key question. It is void after a refusal, a cancel, a timeout, `done`, or when no question comes within `Options.TokenLife` (1 minute by default) of `Env`, of `Bind`, or of the end of a question of the tokens bound with it; unused tokens are swept. So a token in the environment of a long-lived ssh, such as a tunnel's, can't be used once its login is over; the application should call `done` as soon as it knows the login worked (shell does, when the run context is ready).

On Linux a token is bound to a process. The application calls `Bind(env, pid)` with the ssh it started with that environment (for a chain, the outermost; shell gives it through `Options.SSHStarted`). The server then lets in an askpass only if:

- the peer (`SO_PEERCRED`) is this user, runs this program's own file (its `/proc/PID/exe` is the server's, by device and inode), and descends from this process;
- its parents, each running the same file as the bound ssh (by inode, not by name), lead to that very process, by pid and start time, which is a child of this one;
- the number of those is its hop's place: hop n of N under N-n+1 ssh processes, since each hop's ssh is the next one's `ProxyCommand` and `env` execs it in the shell's place.

`Bind` takes the ssh's program file once the child runs it. `exec.Cmd.Start` can return while `/proc/PID/exe` still shows the application's own file, the child's before its `execve` (on a loaded machine about one start in ten, for up to milliseconds); a binding taken then held the wrong file, and every askpass under the real ssh was refused. So while the child runs the application's own file, `Bind` waits for its exec, up to 5 s, checking each time that it is the same child (parent and start time), and a child that never runs another program is refused: an ssh is never the application itself. A test makes that window last (TestBindBeforeExec).

So a program the agent starts, which may read every token from `/proc/<ssh>/environ` (ssh is dumpable), can't ask with them: it is not under that ssh. A test plays that attack against a real two-hop chain (TestSSHChain), directly and under shells named `ssh`. An ssh that a hop starts on its own (such as for a `ProxyJump` of the user's config), which inherits the token but sits one deeper, can't ask either. An unbound token answers nothing. ssh runs the askpass as `/proc/<application pid>/exe`, the file the application runs from, so replacing the binary on disk does not change it. The askpass makes itself non-dumpable (`PR_SET_DUMPABLE` 0) once the server has looked at its `/proc/PID/exe`, before it sends its token. Each hop's token has its own variable, every hop's goes into the outermost ssh's environment, and each askpass takes its hop's token by `BITTLE_SSH_HOP`, which the chain sets per ssh. Tokens never go on a command line; `BITTLE_SSH_HOP=n` does.

On other systems none of that holds: only the folder's mode and the token keep others out, `Bind` checks nothing, inner hops are not told apart, and ssh runs the askpass by `os.Executable()`'s path, so a program that can write the binary's file can become the askpass. On Windows the folder's mode is not an access list, and it is only as private as the temporary folder it is in.

**What the person sees.** The target (user, host, port, hop, purpose) comes from the application, never from the prompt. The prompt is shown as written by ssh or the remote side. The kind of question is decided by its form, not by words in it: only ssh's own question about an unknown key ("The authenticity of host '…' can't be established … (yes/no/[fingerprint])? ", in full), and only as a token's first question, is a host-key question, and only its fingerprint line is shown as the fingerprint. A server's prompts reach askpass as "(user@host) …" since OpenSSH 8.4, so they can't match. With an older ssh, or one whose `ssh -V` the server can't read, a host-key question is believed only if `Target.KnownHosts` agrees (`ssh-keygen -l -F`): no key at all for the host for an unknown key, keys but none of the offered type for a new type; without `KnownHosts` it is refused. A server's prompt comes after ssh has checked the host key, so the file has the key by then. Any other prompt that speaks of yes/no is refused, and voids the token. ssh's question about a key of a new type, for a host known by a key of another type, is its own kind (`newkeytype`) with a warning. OpenSSH 9.6 does not ask it: it fails as for a changed key, and the real-login test checks that. An answer goes only to a question of its kind: `/answer` to a secret, `/accept` to a host-key question, and only to the question whose id the widget's form was made for. When a question ends while the person is typing into it, its replacement is not focused: the widget says "The question changed", names its target, and waits for a click, so keys and Enter typed for one target can't go into another's box. A question says how often one of its kind for its target was asked in the last hour ("asked again"), and shell waits after a failed login (2 s doubling to a minute) and stops after 5 in a row, so a login loop is seen and bounded.

**Host keys.** `SSHOptions(knownHosts, target)` gives ssh `StrictHostKeyChecking=ask`, the application's known-hosts file, `GlobalKnownHostsFile=/dev/null`, `KnownHostsCommand=none`, `HostKeyAlias` set to the target's own known-hosts name, `VerifyHostKeyDNS=no` (an SSHFP record would otherwise be trusted silently), `UpdateHostKeys=no`, `CheckHostIP=no`, `ControlMaster=no` and `ControlPath=none` (a master the user has open would skip the check), and `ForwardAgent=no` and `ForwardX11=no` (`Env` may set `DISPLAY`). Options on the command line win over a user's config; each was checked with `ssh -G` on OpenSSH 9.6, also against a config that sets them otherwise. `HostKeyAlias=none` would be taken as the name "none", so the alias is pinned to the real name instead. The user's config is still read for the rest (keys, proxies, ports); an application that wants none of it adds `-F` with a file of its own. `AddKeysToAgent=no` keeps a passphrase typed here from unlocking the user's agent for good, and `FingerprintHash=sha256` keeps the fingerprint in the form the question expects. An unknown key is a yes/no question with its fingerprint. A changed key makes ssh fail; `AskReplaceKey` fetches the new key with `ssh-keyscan` over a new connection, shows both fingerprints, and replaces the key in that one file only if the person accepts. The application reconnects once, so a changed key never prompts in a loop. For a hop past the first it does not fetch: ssh-keyscan would go from here, not through the hops before. It shows a notice saying how to remove the old key by hand, and fails.

**Not protected against:**

- **A process of the same user**, which includes the agent's own programs on a local run context. It can read a running ssh's environment, tokens and all, but on Linux can't ask with them (above). It can still ptrace ssh or this process where `kernel.yama.ptrace_scope` is 0, read their memory, write into the user's ssh config or `~/.ssh`, or read the browser's storage. Only a separate user account or a container keeps a secret from it. Outside Linux it can ask with a stolen token, with a prompt of its choosing (the widget still shows the real target).
- **Anything that holds guard's token** (its file, or the browser that has the cookie) can answer, accept or cancel a question, as the person can: that token is the person's door.
- **A user config that sends the environment** (`SendEnv *` or `SendEnv BITTLE_*`) sends the tokens and the socket's path to a server that accepts them. `SendEnv=-BITTLE_*` on the command line can't undo it (ssh reads the config after it). They are of no use over there: a token answers only an askpass under its ssh, here.
- **An ssh that makes itself non-dumpable**, or `Programs.SSH` that is a wrapper rather than ssh: the binding can't read the processes it checks, and the logins fail. It never fails open.
- **Prompt text from the remote side.** A hostile sshd can ask for a secret in any words; it can't make a host-key question, but its text can claim anything. The person decides.
- **A key fetched for a changed host.** `ssh-keyscan` makes a new, unauthenticated connection. If someone is in the middle, the new fingerprint is theirs. Only comparing it with one learned another way helps.
- **Every token of a chain in every ssh's environment.** The outermost ssh, and each hop under it, inherits the tokens of all hops. The binding's depth stops one hop's askpass from using another's token on Linux; outside Linux it does not exist, so there only `BITTLE_SSH_HOP` picks the token, and an ssh that a hop starts on its own (a user's `ProxyJump`) asks under that hop's target.
- **tunnel's ssh** reports its pid through `tunnel.Options.Started`, which `bittle serve` gives to `Bind` (through `sshwire`, which sets it with the askpass); an application that leaves it unset gets its tunnels' askpass refused on Linux.
- **A ProxyJump or ProxyCommand of the user's config for the first hop** still applies (the config is read for proxies). Such a jump checks its host key by the user's own files, and can't ask.
- **An SSH hop after a container or WSL hop** runs over there, with that side's config and files, in batch mode.
- **Copies Go and the browser keep.** net/http's read buffers, the kernel's socket buffers, ssh's memory and the browser's JavaScript string can't be zeroed from here. Memory is not locked, so any of it can reach **swap**, and a **core dump** of this process or of ssh can hold it.
- **The person typing a secret elsewhere**, such as into the chat, where the model sees it.
- **The handler alone.** It has no login of its own; it relies on guard. Its POSTs need a header that a form can't send.
- **A two-step login** (a password, then a code, in one ssh): the second question is refused, so such a login fails rather than being weakened.
- **A remote host that is already compromised.**

## tunnel and frame

Through two hostile reviews by fresh readers; what they found, and what was done, is at the end of this section.

**What it protects.**

- **The forward.** ssh forwards to a unix socket in a 0700 folder, never to a TCP port. It runs with `StrictHostKeyChecking=ask`, the application's own known-hosts file, `ExitOnForwardFailure`, no control master, and a clean environment: PATH, HOME and what `Options.Askpass` gives, nothing else. Without an askpass it runs in batch mode and can ask nothing. A target or host that could pass for an option is refused, and the target comes after `--`. A changed host key or a refused login stops the tunnel ("failed"); it is not retried, so there is no prompt loop and no lockout. With an askpass, a run that ends before its socket appeared stops the tunnel too, unless ssh's message shows it never reached the login, since it may have asked the person; a tunnel that never came up stops after 5 tries. The socket's folder may not hold a colon (ssh's `-L` would split there) or be too long for a socket's path; one the module made is removed by `CloseAll`, and a socket is removed only once ssh is gone.
- **Its own origin.** Each tunnel is `http://t-RANDOM.localhost:PORT`, on its own loopback port. Its page can't read the application's responses, its DOM or another tunnel's, since each is another origin. A far end's `Set-Cookie` loses any `Domain`, so its cookies stay host-only, and one of the tunnel's own cookie name is dropped.
- **Its token.** The tunnel's cookie holds 256 random bits and is HttpOnly. The person's door hands out a login link with a one-time code (256 bits, two minutes); the login path sets the cookie and redirects to `/`. Every other request needs the cookie; every cookie of its name is tried, since another port of the host name can set one that comes first. The agent's commands print a tunnel's name and state, never a link or a code.
- **Its page reaches only its own origin.** Every answer of a tunnel, refusals too, carries `Content-Security-Policy: connect-src 'self'; frame-src 'self'; form-action 'self'; frame-ancestors 'self' APP`, where APP is `Options.Ancestors`, the application's origins (`bittle serve` gives its address and the `localhost` name with its port). A far end's own policy applies as well, and can only narrow it. So the page can't read a local server that allows any origin, can't send a blind fetch or form POST to a localhost port, can't frame the application or another tunnel (with that tunnel's cookies), and no other site can frame it to trick clicks. Without `Ancestors`, only the tunnel itself may frame its pages, and it opens in a tab.
- **Checks on every request.** The Host header must be the tunnel's own (`421` otherwise), against DNS rebinding. A websocket, and anything but GET and HEAD, must carry the tunnel's exact Origin. A request that the browser marks as from another site (`Sec-Fetch-Site`) may only load the tunnel as a page, not fetch from it. Checked by `examples/tunnel/browser.mjs` in Chromium, Firefox and WebKit, framed and in a tab: a hostile tunnel page could not read the application, its cookie, another tunnel or a CORS-* local server; its fetches, POSTs, forms, frames and websocket to the application, another tunnel and a localhost port were stopped before they left the browser; a websocket to its own origin worked; top navigation, popups and `parent.document` were blocked; another site could not frame a tunnel.
- **What goes to the far end.** Only the cookies it set itself through this tunnel; never the tunnel's cookie; request headers from an allowlist (DECISIONS.md), so no `Referer`, `Sec-Fetch-*`, client hints, `Forwarded` or `X-Forwarded-*`. `Authorization` passes, since a browser sends it to the tunnel's origin only from that origin's own challenge or script. Answers lose every `Access-Control-*` header, so the far end can't open itself to other origins, and carry `Referrer-Policy: no-referrer`. A 1xx answer keeps only `Link`, so an Early Hints `Set-Cookie` can't skip the rewrite. No URL or query string is logged.
- **frame.** `sandbox="allow-scripts allow-same-origin allow-forms"`, `referrerpolicy=no-referrer`, `allow=""`: no top navigation, no popups, no camera or the like. The origin it keeps is the tunnel's.
- **The two doors.** A tunnel the agent asks for waits as "pending" until the person allows it in the widget, which shows the target and remote from the module's record, unless `Options.Allowed` covers it: a target alone covers only its far end's loopback, other remotes need their own entry. Each tunnel has an id, new for every open; the person's approve, login and close carry it with the target and remote shown, so the agent can't swap a tunnel under a name between what the person sees and what they click. The agent lists, checks and closes only tunnels it opened, so the person's targets stay unseen; it holds at most 8 of the 32, opens at most 4 at once and then one every 15 s (a close and an open again count), and a pending tunnel goes after 10 minutes.
- **The person's click.** The agent can add and remove rows at will, to put a button under the person's pointer. Its requests are in a block of their own, after the person's tunnels, and never among them; rows keep their place, the person's first, so the person's rows never move for the agent. Allow is disabled until its row has stayed put on the screen for a second, and it opens a modal dialog that names who asked, the name, the target and the remote; the dialog's Allow waits a second too. Checked in the three browsers: a request opened while the person aims at Show leaves Show under the pointer, and a click on a fresh Allow does nothing.

**What it does not protect.**

- **The tunnel's cookie goes to every port of its host name.** Cookies are kept by host, not port, and it is `SameSite=None`, so any page can make the browser send it to `t-X.localhost` on another port. The far end's page knows its own host name; another local user's server on a loopback port, aimed at by such a page, gets the cookie and can use the tunnel as the person until it closes. The host name's 32 random bits keep out only those who have not seen it. A cookie can't be bound to a port; a token in every path would, but breaks pages that use absolute paths.
- **A reconnect asks again.** A tunnel that was up and dropped is brought back without a limit, and with an askpass each reconnect is a new prompt for the person (secret remembers nothing). A refused or cancelled one stops it.
- **`X-` headers pass to the far end.** A browser adds none by itself, but an extension can, and those go to the far end.
- **Cookies are `SameSite=None`.** The application's frame is another site than the tunnel, and Chromium neither sets nor sends a Lax or Strict cookie in such a frame (tested). So the tunnel's cookie, and the far end's (rewritten the same way), go with cross-site requests too. Each is set twice: first `SameSite=Lax` without `Secure`, then `SameSite=None; Secure`, which replaces it in Chromium and Firefox; WebKit stores no `Secure` cookie from `http://`, so it keeps the Lax one. `Secure` adds nothing here: the tunnel is plain HTTP on loopback and its cookies are host-only, so they never cross a network. The Origin and `Sec-Fetch-Site` checks stand in for SameSite; a browser that sends no `Sec-Fetch-*` headers can still make a cross-site GET that carries the cookie, without reading the answer. A far end with side effects on GET is exposed to that, as it would be on its own.
- **Browsers that block third-party cookies** (WebKit and Safari, strict settings) can't show a tunnel in the frame: the frame gets 401. The widget's Tab opens it in a tab, where its cookie works (checked in WebKit).
- **Blind GETs and navigations.** The policy leaves images, scripts, styles and the page's own navigation free, since a far end's UI loads them from anywhere. So a tunnel's page can still make the browser send a GET to a localhost port, without reading the answer, or navigate its frame or tab there. A local server with side effects on GET is exposed to that, as it is to any web page. (`navigate-to` would close this; no browser has it.)
- **The names of the person's tunnels.** The agent's open of a name the person uses fails with "a tunnel named X is open", which tells it the name exists; the target and remote stay unseen.
- **A pending request's place.** The arming is by position on the screen: a scroll of the person's own also waits a second. The dialog is the real guard; a person who confirms without reading it allows what it says.
- **The far end's own page.** It is untrusted, and can do anything its own origin may: show a fake login form, or ask the person for a secret. The frame's title names the tunnel, not the page's claims.
- **The application's handler.** `Handler` checks nobody; approve and close are only as safe as the guard in front of them. Without guard's Origin check, a tunnel's page could POST to it blind.
- **A process of the same user** can connect to the socket directly, read the cookie from the browser's storage or the module's memory, or ptrace ssh. That includes the agent's programs on a local run context.
- **A browser that doesn't resolve `*.localhost` to loopback**: the tunnel doesn't load, since only its own host name is accepted.
- **A compromised far end, or an sshd** that lies about the forward.

**What the first hostile review found, and what was done.**

- The agent could swap a tunnel's target between what the person saw and approved, since approve, login and close took a name: ids, with the target and remote shown.
- The agent could close the person's tunnels: only its own now.
- `Allowed` covered the target only, so the agent could forward to anything the far end reaches: a target alone now covers its loopback only.
- Login failures other than a changed key or "Permission denied" were retried for ever, each a new askpass prompt: fatal before the socket with an askpass, at most 5 tries.
- The agent could fill all 32 slots, and pending never expired: 8 for the agent, 10 minutes.
- A data race in `Check`, and a stale "up" after "down" from a run that had ended: reads under the lock, run numbers.
- `CloseAll` left the temporary folder, `Close` removed the socket before ssh was surely dead, and the folder's path was not checked: done.
- Header stripping was a denylist, and `Authorization` passed for good after one `WWW-Authenticate`: an allowlist, and `Authorization` decided (DECISIONS.md).
- A `Set-Cookie` in a 1xx answer skipped the rewrite: 1xx keep only `Link`.
- The cookie on other ports of the tunnel's name: written down above, not fixed.

**What the second review found, and what was done** (2026-12-24):

- The agent could steal the person's click: Allow and Show shared a column, and rows were redrawn by name every 2 s, so a pending row could slide under the pointer (an agent tunnel to `10.0.0.5:2375` was allowed by a click aimed at another tunnel's Show). The agent's requests in their own block, rows that keep their place, Allow armed after a second and confirmed in a dialog, and a token bucket for the agent's opens.
- A tunnel's page was a launch point into the person's loopback: reading a CORS-* local server, blind POSTs to localhost ports, frames of other tunnels with their cookies. The proxy's own policy on every answer, with `frame-ancestors`.
- Tunnels did not work in WebKit: the `Secure` cookie was never stored on `http://t-X.localhost`. The cookie set twice, and a Tab button.
- A nameless `Set-Cookie` passed `inbound`, and the login check took the first cookie of its name: dropped, and every one tried.
- A target's host could start with `-` (`a@-ebash`): user and host checked apart, and lengths capped at 255.
- The agent's list and check showed the person's tunnels: only its own now.
- The guard section said a tunnel page on `a.localhost` is same-site with the application; it is cross-site in Chromium and Firefox. Corrected.

## approve

- **The two doors.** Only the person's handler, behind guard, decides; the agent has no word for it. A decision names the prompt of the job shown, so a stale page never decides the next job.
- **No click theft.** Approve does nothing until the program and the button have stayed put on a visible page for a second, so a job that comes or moves under the pointer is not approved by a click meant for the one before (the risk tunnel's review found). Edit and Reject work at once.
- **The check runs nothing.** An edit is read with `bash -n`, from stdin, with `BASH_ENV` and `ENV` emptied, within 10 s. For a remote run context it is not checked, and the widget says so.

## connections

Connections has had a hostile review (2026-12-24); its findings are fixed or listed here.

**What it protects.**

- **A credential stays in memory.** A typed key, password, secret or token is held only in this process's memory: never in trak, a log, an event, a URL, an error text or a program's environment. A definition holds no secret, and one whose URL holds a login, a query or a fragment is refused, at `Put` and at `Load` alike. After a restart a connection that needs a login is `needs login`. A login comes only in a POST body (with `X-Bittle: 1`) and is never answered back.
- **It goes only where it was typed for.** A login is set only on the definition it was made for: an edit, a delete and re-create, or a logout while it is under way (a token exchange takes up to 30 s) drops it. The login form shows the URL and sends it; a login for a URL that is no longer the connection's (an edit from another tab) is refused. An edit of the URL, method, header, token URL, scope or `plain_http` forgets the login. No redirect to another scheme, host or port is followed, whatever `Client` the application passes, so neither a custom header nor a token request's secret (resent on 307 and 308) goes elsewhere. A login over plain `http://` to a host that is not loopback is refused unless the definition allows it (`plain_http`).
- **What an endpoint sends back.** Every error is scrubbed of every 4 bytes of every secret, without case, plain, URL-encoded, JSON-escaped and in base64 (the `user:password` pair too), and backend decodes an error body's JSON before that and never shows a raw body. A token endpoint's refusal shows only its status and OAuth error code. A reply, or a streamed part, that holds 8 bytes of a secret in any of those forms is refused with an error and never reaches the record, the events or a program. A secret shorter than 8 characters is refused at login (and an env or file key at each request), so a piece of it can't pass as chance.
- **The key file.** The `file` method reads a regular file of at most 64 KiB, not through a symbolic link on Unix.
- **Tested.** `examples/connections` sends a known key through the page's login; the endpoint echoes it URL-encoded, in base64, JSON-escaped and inside replies (one streamed in 3-byte pieces), then refuses it and echoes its end; a session runs `env` through the connection; the person logs out. The record, every file of the folder, the logs, the events, every HTTP answer and the environment hold no 4 bytes of it, nor 8 of any encoded form. With the scrubbing switched off the same search finds the echoes. `connections/review_test.go` repeats each attack of the review.

**Not protected against:**

- **Copies in memory.** A typed value is a Go string, and so are the headers made from it: they can't be zeroed, stay until collected, and net/http and the browser keep copies of their own. Memory is not locked, so any of it can reach **swap**, and a **core dump** can hold it.
- **A process of the same user**, the agent's own programs on a local run context included: it can read this process's memory, or the browser's. **A key file the agent's programs can reach**, for the `file` method, they can read; keep it outside the run context's reach, or use a typed login. An `env` key is in this process's environment, which a program of the same user can read in `/proc`; `shell` does not pass it to programs.
- **Edges of an echo.** Up to 3 bytes at each edge of an echoed secret can stay in an error, and up to 7 in a reply; a 4-byte piece of a key can hide a harmless word in an error. Other encodings than those listed (hex, a base64 that starts mid-secret, a key cut into pieces with other text between) are not looked for.
- **A short key ID or user name.** They are not secrets in the same way and have no minimum length; they are scrubbed from errors, but not looked for in replies.
- **Password managers.** Password boxes are `autocomplete="new-password"`, since browsers ignore `off` for them; a password manager can still offer to save what was typed.
- **`plain_http`.** A definition that sets it sends its login where anyone on the way can read it.
- **The handler alone.** It has no login of its own; it relies on guard. Its POSTs need a header that a form can't send.
- **The endpoint itself.** It gets the credential; a hostile or compromised endpoint can use it.

**What the hostile review found, and what was done.**

- A Put, a delete and re-create, or a logout during a token exchange let the new login land on the changed connection, so the token went to an attacker's URL: the snapshot, the logout count, and the URL in the login body.
- Model replies were never scrubbed, so an endpoint echoing `Authorization` put the key into the record, the events and a program: such a reply is refused, streamed parts checked across their bounds.
- The token error showed the secret URL-encoded, and Basic's base64 passed: every form is scrubbed, without case, and `error_description` is not shown.
- backend showed a raw body when it had no message, and JSON-escaped text passed the scrub: never a raw body, and the message decoded first.
- The application's own `Client` could follow a redirect to another host with a custom header or a token request's body: every client is wrapped.
- `Load` trusted the record (a name like `../x/y`, a URL with a login or query, the header `Host`, a bogus method shown as ready): each item is checked and a bad one skipped.
- Secrets under 4 bytes were never scrubbed: under 8 characters is refused. `Delete` did not tell `Changed`: it does. A login over plain http to another host was allowed: `plain_http`. The key file was read unbounded from any path: bounded, regular, no link.
- backend's `TestFakeStalls` was flaky on Go 1.22: a nil channel for a stall.

## web

web has had two hostile reviews (2026-12-24); their findings are fixed or listed here. Its only file access is a program's output file, which the output endpoint serves; everything else comes from the record and the host.

**What it does.** The output file's path comes from the runner, and lies below the program's working folder, which the program can change. The default `Options.Open` goes to it one name at a time from the working folder (the folder that holds the path's last `.bittle`, where shell's runner keeps a session's folder; with no `.bittle` in the path, the runner's folder that holds `out/`), with `openat` and `O_NOFOLLOW` at every step on Linux, so a link anywhere below that folder (`out`, the session's folder, `.bittle`, or the file) is refused, whenever it was made and by a web that saw nothing before. It opens without waiting (no FIFO holds a request), and takes only a regular file of this user's with one name (no hard link to another of the user's files). web also keeps the identity of each output file as it first opened it, at the event that names it or the program's first output, and later serves only that file, so a file moved over it is refused. Opening it there happens off the event path, at most twice per program, so a slow `Open` (a hung network file system) holds only that, and the requests for that file, never the event streams. A session that `Options.Remote` names has no file opened here. `offset` and `limit` are clamped, so no page can overflow.

**Not protected against:**

- **A file moved over the output file before web first opened it**, or while web was down: a restarted web, or one that was cut off (`lost`), knows the file from its first request on. The identities are kept in memory only; the host records no inode. The folders on the way are checked whenever, the file's identity only from then on.
- **Folders above the working folder.** The path up to it is followed as it is, links and all: it is the person's (their home, a project). A program that can write there, as a local one can, could swap the working folder itself; only a run context of its own stops that.
- **Other Unix systems than Linux.** Go 1.22's `syscall` has no `openat` there, so each folder on the way is looked at before and after the open and one that is a link or changed is refused: that narrows a swap in the moment of the open, but does not close it.
- **Windows.** The file is opened only if it is no reparse point and the file opened is the one looked at before; the folders on the way are not checked, so a junction or a link to a folder below the working folder is followed.
- **An application's own `Options.Open`**, such as a plain `os.Open`, has none of these checks; bittle serve and Sophie should use `Options.Remote` and the default.
