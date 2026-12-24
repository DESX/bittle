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

Not yet reviewed by a fresh reader. What the code does, and what it doesn't:

**The path of a value.** The person types it into the widget, which sends it in one `POST` to `secret`'s handler (behind guard) and empties the box at once. The handler reads it into one byte slice and hands that to the waiting question, which writes it to the askpass process over the unix socket and zeroes it. The askpass process reads it into a fixed buffer, writes it to its stdout, which is ssh's pipe, and zeroes the buffer. It is never in a log, an event, the list of questions, an error text, a command line, the environment or a file. Nothing is remembered: each ask is new. A test sends a known secret through a fake ssh and through a real ssh login (a user-level sshd on loopback, a key with a passphrase) and searches the logs, the events, the environment, ssh's stderr, sshd's log and the temporary folders for it.

**Who may ask.** The socket is mode 0600 in a fresh folder of mode 0700, so another user can't connect. Each ssh gets its own token, 256 random bits, which serves one secret question (and before it at most one host-key question) and is void after a refusal, a cancel, a timeout or `done`. On Linux the module also checks the peer with `SO_PEERCRED`: the same user, and a process that this process started (its parents, read in `/proc`, lead here). On other systems only the folder's mode and the token keep others out; on Windows the folder's mode is not an access list, and it is only as private as the temporary folder it is in.

**What the person sees.** The target (user, host, port, hop, purpose) comes from the application, never from the prompt. The prompt is shown as written by ssh or the remote side.

**Host keys.** `SSHOptions` gives ssh `StrictHostKeyChecking=ask`, the application's known-hosts file, and `UpdateHostKeys=no` and `CheckHostIP=no`, so nothing is added silently; options on the command line win over a user's config. An unknown key is a yes/no question with its fingerprint. A changed key makes ssh fail; `AskReplaceKey` fetches the new key with `ssh-keyscan` over a new connection, shows both fingerprints, and replaces the key in that one file only if the person accepts. The application reconnects once, so a changed key never prompts in a loop.

**Not protected against:**

- **A process of the same user**, which includes the agent's own programs on a local run context: they are descendants of the application, so the peer check lets them in. Such a program can read a running ssh's environment in `/proc` and ask with its token before ssh does, with a prompt of its choosing (the widget still shows the real target); it can ptrace ssh or this process, read their memory, or read the browser's storage. Only a separate user account or a container keeps a secret from it.
- **Prompt text from the remote side.** A hostile sshd can ask for anything, in any words, also text that looks like ssh's own host-key question. The person decides.
- **A key fetched for a changed host.** `ssh-keyscan` makes a new, unauthenticated connection. If someone is in the middle, the new fingerprint is theirs. Only comparing it with one learned another way helps.
- **Copies Go and the browser keep.** net/http's read buffers, the kernel's socket buffers, ssh's memory and the browser's JavaScript string can't be zeroed from here. Memory is not locked, so any of it can reach **swap**, and a **core dump** of this process or of ssh can hold it.
- **The person typing a secret elsewhere**, such as into the chat, where the model sees it.
- **The handler alone.** It has no login of its own; it relies on guard. Its POSTs need a header that a form can't send.
- **A two-step login** (a password, then a code, in one ssh): the second question is refused, so such a login fails rather than being weakened.
- **A remote host that is already compromised.**

## tunnel and frame

Not built yet.
