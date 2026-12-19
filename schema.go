package bittle

// schemaText is the trak schema. Everything that changes over time is a list.
func schemaText() string {
	return schemaHead + "\n" +
		settingsType("settings", "Session settings. The root's copy holds the defaults for new sessions.", sessionSettings) + "\n" +
		settingsType("globals", "Settings of the engine itself.", globalSettings) + "\n" +
		schemaRest
}

const schemaHead = `# Sessions of an agent that works in bash, with every setting, turn and output.

root bittle {
  opened: list(opened),           # each time a program opened this file
  defaults: settings,             # what a new session starts from
  global: globals,
  backends: list(connection),     # the last one of a name counts
  logins: list(login),
  sessions: list(session),        # a hidden session is a removed item
}
`

const schemaRest = `# A program opened this file.
object opened {
  app: str,
  version: str,
}

# A connection to a model backend, added, changed or removed.
object connection {
  name: str,
  kind: str,
  options: text,                  # name=value lines; never a secret
  state: enum(connected, removed),
}

# A login attempt. What was typed is never written here.
object login {
  backend: str,
  method: str,
  outcome: enum(ok, failed, expired, logged_out),
  note: opt(str),
  expires: opt(num),              # ms since 1970
}

# One session.
object session {
  parent: opt(path),              # the session that started it
  audits: opt(path),              # an audit session: the task
  depth: num,                     # 0: started by a person
  folder: str,                    # its harness folder, below the working directory
  mark: str,                      # the word that marks the user's messages
  name: list(str) = "",
  path: list(str) = "",           # its virtual folder in the session tree
  notify: list(notify),
  settings: settings,
  state: list(state),
  inbox: list(message),           # messages on their way to the model
  contexts: list(context),
  tasks: list(task),
  turns: list(turn),
}

# Who hears when the session stops.
object notify {
  person: enum(on, off),
  session: opt(path),
}

# What the session is doing from here on.
object state {
  state: enum(idle, waiting, generating, bash, watchdog, approval, trouble, auditing),
  detail: opt(str),
  turn: opt(num),
}

# A message to the model.
object message {
  from: enum(user, session, harness),
  source: opt(path),              # the session it came from
  text: text,
  quiet: enum(on, off) = off,     # does not wake an idle session
}

# A model session: the conversation starts anew here.
object context {
  first: num,                     # its first turn
  document: opt(text),            # the session document it starts from
}

# A task the agent declared.
object task {
  title: str,
  document: str,                  # the file the agent writes to
  turn: opt(num),                 # the turn that started it
  status: list(status),
}

object status {
  state: enum(open, complete, auditing, accepted, returned, fixed, unaudited),
  text: opt(text),                # the claim, or the verdict
  document: opt(text),            # the task document at this moment
  audit: opt(path),               # the audit session
}

# One prompt to the model and what came of it.
object turn {
  kind: enum(user, auto, watchdog, timeout, resume, compact),
  by: enum(user, session, harness),
  about: opt(num),                # watchdog, timeout: the turn whose script runs
  inbox: num,                     # messages delivered up to and including this turn
  message: opt(text),             # the messages in this prompt, as written
  prompt: text,                   # everything that was sent
  chat: list(text),               # lines for the chat window
  reply: list(reply),
  launch: list(launch),
  exit: list(exit),
  result: list(result),
}

# The model's answer, checked.
object reply {
  text: text,
  latency: num,                   # ms, with retries
  retries: num,
  used: num,                      # tokens in the context
  limit: opt(num),
  check: enum(ok, syntax, no_start),
  error: opt(text),
  level: opt(num),                # watchdog level
  summary: opt(str),
}

# The script started, or was refused.
object launch {
  approval: enum(auto, approved, edited, rejected),
  edited: opt(text),              # the script as the person changed it
  reason: opt(text),
  file: opt(str),                 # where its full output is
}

# The script ended.
object exit {
  reason: enum(ended, killed, timeout, lost),
  code: opt(num),
  duration: num,                  # ms
  bytes: num,                     # output in all
  output: text,                   # the part of it kept here
  kept: enum(all, part) = all,
}

# The agent called done or blocked.
object result {
  kind: enum(done, blocked),
  text: text,
}
`

// Schema returns the trak schema, for tools that write or read a file without
// an engine.
func Schema() string { return schemaText() }
