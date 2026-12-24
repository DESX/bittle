# Security

What Bittle's modules protect, and what they don't. The design is in [ARCHITECTURE.md](ARCHITECTURE.md), sections 1.5 and 7. Each module that handles a secret or an untrusted page fills in its own section here once it is built and has had a hostile review. Until then, nothing here is a claim.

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

## secret

Not built yet.

## tunnel and frame

Built; not yet through its hostile review.

**What it protects.**

- **The forward.** ssh forwards to a unix socket in a 0700 folder, never to a TCP port. It runs with `StrictHostKeyChecking=ask`, the application's own known-hosts file, `ExitOnForwardFailure`, no control master, and a clean environment: PATH, HOME and what `Options.Askpass` gives, nothing else. Without an askpass it runs in batch mode and can ask nothing. A target or host that could pass for an option is refused, and the target comes after `--`. A changed host key or a refused login stops the tunnel ("failed"); it is not retried, so there is no prompt loop and no lockout.
- **Its own origin.** Each tunnel is `http://t-RANDOM.localhost:PORT`, on its own loopback port. Its page can't read the application's responses, its DOM or another tunnel's, since each is another origin. A far end's `Set-Cookie` loses any `Domain`, so its cookies stay host-only, and one of the tunnel's own cookie name is dropped.
- **Its token.** The tunnel's cookie holds 256 random bits and is HttpOnly. The person's door hands out a login link with a one-time code (256 bits, two minutes); the login path sets the cookie and redirects to `/`. Every other request needs the cookie. The agent's commands print a tunnel's name and state, never a link or a code.
- **Checks on every request.** The Host header must be the tunnel's own (`421` otherwise), against DNS rebinding. A websocket, and anything but GET and HEAD, must carry the tunnel's exact Origin. A request that the browser marks as from another site (`Sec-Fetch-Site`) may only load the tunnel as a page, not fetch from it. Checked in headless Chromium: a hostile tunnel page could not read the application, its cookie, or another tunnel; its fetches, POSTs and websocket to another tunnel were refused before the far end; top navigation, popups and `parent.document` were blocked.
- **What goes to the far end.** Only the cookies it set itself through this tunnel; never the tunnel's cookie; `Authorization` only once it asked for HTTP authentication; no `Referer`, no `X-Forwarded-*`. Answers lose every `Access-Control-*` header, so the far end can't open itself to other origins, and carry `Referrer-Policy: no-referrer`. No URL or query string is logged.
- **frame.** `sandbox="allow-scripts allow-same-origin allow-forms"`, `referrerpolicy=no-referrer`, `allow=""`: no top navigation, no popups, no camera or the like. The origin it keeps is the tunnel's.
- **The two doors.** A tunnel the agent asks for to a target not in `Options.Allowed` waits as "pending" until the person allows it in the widget, which shows the target from the module's record.

**What it does not protect.**

- **Cookies are `SameSite=None`.** The application's frame is another site than the tunnel, and Chromium neither sets nor sends a Lax or Strict cookie in such a frame (tested). So the tunnel's cookie, and the far end's (rewritten the same way), go with cross-site requests too. The Origin and `Sec-Fetch-Site` checks stand in for SameSite; a browser that sends no `Sec-Fetch-*` headers can still make a cross-site GET that carries the cookie, without reading the answer. A far end with side effects on GET is exposed to that, as it would be on its own.
- **Browsers that block third-party cookies** (Safari, strict settings) can't show a tunnel in the frame; it opens in a tab only if the widget has no frame.js.
- **Clickjacking of a tunnel's page** by another page: the module sends no `frame-ancestors` for it, since it doesn't know the application's origin.
- **The far end's own page.** It is untrusted, and can do anything its own origin may: show a fake login form, or ask the person for a secret. The frame's title names the tunnel, not the page's claims.
- **The application's handler.** `Handler` checks nobody; approve and close are only as safe as the guard in front of them. Without guard's Origin check, a tunnel's page could POST to it blind.
- **A process of the same user** can connect to the socket directly, read the cookie from the browser's storage or the module's memory, or ptrace ssh. That includes the agent's programs on a local run context.
- **A browser that doesn't resolve `*.localhost` to loopback**: the tunnel doesn't load, since only its own host name is accepted.
- **A compromised far end, or an sshd** that lies about the forward.
