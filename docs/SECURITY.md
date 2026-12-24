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

Not built yet.
