package bittle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/internal/store"
)

// One table of commands serves the page, a terminal and the shell of every
// session. Who calls decides what is allowed.

// caller is who gave a command: the person, or a script of a session.
type caller struct {
	s    *session // nil: the person
	run  int      // the shell's number of the script
	json bool
}

type usageError string

func (u usageError) Error() string { return "usage: " + string(u) }

var errNotAllowed = errors.New("not allowed: this session's settings don't permit it")

// Command runs one command as the person. out is text for people, or JSON if
// args holds --json. code is the exit code.
func (e *Engine) Command(ctx context.Context, args []string) (out string, code int) {
	return e.command(ctx, &caller{}, args)
}

// plain commands hold nobody's text, so --json may also come last.
var plain = map[string]bool{"session list": true, "session show": true, "session search": true, "settings show": true,
	"backend list": true, "backend kinds": true, "task list": true, "task show": true, "version --json": true}

func (e *Engine) command(ctx context.Context, c *caller, args []string) (string, int) {
	rest := args
	if len(args) > 0 && args[0] == "--json" {
		c.json, rest = true, args[1:]
	} else if n := len(args); n > 1 && args[n-1] == "--json" && plain[strings.Join(args[:2], " ")] {
		c.json, rest = true, args[:n-1]
	}
	v, text, err := e.dispatch(ctx, c, rest)
	if err != nil {
		if c.json {
			b, _ := json.Marshal(map[string]string{"error": err.Error()})
			return string(b), 1
		}
		return err.Error() + "\n", 1
	}
	if c.json {
		if v == nil {
			v = map[string]string{"text": text}
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err.Error(), 1
		}
		return string(b), 0
	}
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return text, 0
}

// request answers a command given in a script of this session.
func (s *session) request(run int, args []string) (string, int) {
	ctx, cancel := context.WithTimeout(s.e.ctx, 2*time.Minute)
	defer cancel()
	return s.e.command(ctx, &caller{s: s, run: run}, args)
}

// script returns the run that gave the command; nil if it is over.
func (c *caller) script() *run {
	c.s.runMu.Lock() // a script can be quicker than the code that started it
	defer c.s.runMu.Unlock()
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.s.runs[c.run]
}

// flags splits arguments into flags and the rest. valued names the flags that
// take a value; multi collects all values of a flag.
func flags(args []string, valued ...string) (rest []string, val map[string]string, multi map[string][]string, err error) {
	val, multi = map[string]string{}, map[string][]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(rest, args[i+1:]...), val, multi, nil
		}
		name, ok := strings.CutPrefix(a, "--")
		if !ok || name == "" || strings.ContainsAny(name, " \n") {
			rest = append(rest, a)
			continue
		}
		takes := false
		for _, v := range valued {
			takes = takes || v == name
		}
		if !takes {
			val[name] = "on"
			continue
		}
		if i++; i >= len(args) {
			return nil, nil, nil, fmt.Errorf("--%s needs a value", name)
		}
		val[name] = args[i]
		multi[name] = append(multi[name], args[i])
	}
	return rest, val, multi, nil
}

func known(val map[string]string, names ...string) error {
	for k := range val {
		ok := false
		for _, n := range names {
			ok = ok || n == k
		}
		if !ok {
			return fmt.Errorf("no flag --%s here", k)
		}
	}
	return nil
}

func pairs(args []string) (map[string]string, error) {
	out := map[string]string{}
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok {
			return nil, fmt.Errorf("%q is not KEY=VALUE", a)
		}
		out[k] = v
	}
	return out, nil
}

// Commands returns the words that begin a command.
func Commands() []string {
	return []string{"session", "settings", "backend", "answer", "forget", "task", "version", "help",
		"start", "chat", "done", "blocked", "kill", "audit"}
}

// Help returns the text of the help command.
func Help(prefix string, args []string) string {
	if len(args) > 0 && args[0] == "fake" {
		return backend.FakeHelp + "\n"
	}
	return strings.ReplaceAll(`Sessions
  P session start [--name N] [--path P] [--notify person|S] [--parent S] [--set KEY=VALUE]... [TEXT]
  P session list [--all] [--under PATH]
  P session show S [--turns N]
  P session send S TEXT
  P session stop S
  P session name S NAME | path S PATH | hide S | unhide S
  P session notify S person|S2|person,S2|none
  P session approve S [--edit SCRIPT] | reject S [REASON]
  P session connect S
  P session search TEXT [--in S] [--max N]
Settings
  P settings show [defaults|global|S]
  P settings set defaults|global|S KEY=VALUE...
Backends
  P backend list | kinds
  P backend add NAME KIND [OPTION=VALUE]... | remove NAME
  P backend login NAME METHOD [FIELD=VALUE]... | logout NAME
Questions of a run context
  P answer ID TEXT [--remember] | answer ID --cancel
  P forget
Tasks
  P task list S | task show S N
In a script
  P start LEVEL SUMMARY | chat TEXT | done TEXT | blocked TEXT | kill
  P task start TITLE | task complete TEXT | audit accept|return|fixed TEXT
Other
  P version | help | help fake
S is a session such as s12. An argument that is just - is read from standard
input. --json gives JSON.
`, "  P ", "  "+prefix+" ")
}

// dispatch runs a command. v is the answer for --json, text for people.
func (e *Engine) dispatch(ctx context.Context, c *caller, args []string) (v any, text string, err error) {
	if len(args) == 0 {
		return nil, Help(e.cfg.Prefix, nil), nil
	}
	word, args := args[0], args[1:]
	if c.s != nil {
		switch word {
		case "settings", "backend", "answer", "forget":
			return nil, "", fmt.Errorf("%s is for the user only", word)
		}
	}
	switch word {
	case "help":
		return nil, Help(e.cfg.Prefix, args), nil
	case "version":
		return map[string]string{"app": e.cfg.App, "version": e.cfg.Version, "engine": Version},
			fmt.Sprintf("%s %s (engine %s)", e.cfg.App, e.cfg.Version, Version), nil
	case "session":
		return e.sessionCommand(ctx, c, args)
	case "task":
		return e.taskCommand(ctx, c, args)
	case "settings":
		return e.settingsCommand(args)
	case "backend":
		return e.backendCommand(ctx, args)
	case "answer":
		const usage = usageError("answer ID TEXT [--remember] | answer ID --cancel")
		if len(args) < 2 || len(args) > 3 || len(args) == 3 && args[2] != "--remember" {
			return nil, "", usage
		}
		// The text may begin with dashes: it can be a password.
		if len(args) == 2 && args[1] == "--cancel" {
			return nil, "", e.asks.reply(args[0], askAnswer{})
		}
		return nil, "", e.asks.reply(args[0], askAnswer{text: args[1], ok: true, remember: len(args) == 3})
	case "forget":
		return nil, fmt.Sprintf("Forgot %d answers.", e.asks.forget()), nil
	case "start", "chat", "done", "blocked", "kill", "audit":
		if c.s == nil {
			return nil, "", fmt.Errorf("%s only works in a session's script", word)
		}
		text, err := e.scriptCommand(c, word, args)
		return nil, text, err
	}
	return nil, "", fmt.Errorf("no command %q; see help", word)
}

// scriptCommand handles what an agent says about its own run.
func (e *Engine) scriptCommand(c *caller, word string, args []string) (string, error) {
	s, r := c.s, c.script()
	text := strings.Join(args, " ")
	switch word {
	case "start":
		return "", nil // checked before the script ran
	case "chat":
		if strings.TrimSpace(text) == "" {
			return "", usageError("chat TEXT")
		}
		turn := fmt.Sprintf("%s.turns.%d", s.path, s.lastTurn()) // a script left in the background
		if r != nil {
			turn = r.t.path
		}
		_, err := e.w.Append(turn+".chat", strings.ReplaceAll(text, s.mark, "…"))
		return "", err
	case "kill":
		s.mu.Lock()
		main := s.main
		s.mu.Unlock()
		if main == nil || main == r {
			return "", errors.New("kill is for a check script, while the main script runs")
		}
		s.kill(main, "killed")
		s.scriptSaid(false)
		return "The main script is being killed.", nil
	case "done", "blocked":
		if strings.TrimSpace(text) == "" {
			return "", usageError(word + " TEXT")
		}
		if r == nil {
			return "", errors.New("this script is over already")
		}
		return "", s.setResult(r, word, text)
	case "audit":
		if s.audits == "" {
			return "", errors.New("this is not an audit session")
		}
		state := ""
		if len(args) > 1 {
			state = map[string]string{"accept": "accepted", "return": "returned", "fixed": "fixed"}[args[0]]
			text = strings.TrimSpace(strings.Join(args[1:], " "))
		}
		if state == "" || text == "" {
			return "", usageError("audit accept|return|fixed TEXT")
		}
		if r == nil {
			return "", errors.New("this script is over already")
		}
		if err := e.giveVerdict(s, state, text); err != nil {
			return "", err
		}
		return "", s.setResult(r, "done", "Audit: "+state+". "+text)
	}
	return "", fmt.Errorf("no command %q", word)
}

// setResult notes that the run ends with this script. In a check script that
// is only meant if the main script is being killed.
func (s *session) setResult(r *run, kind, text string) error {
	s.mu.Lock()
	if r.check && s.main != nil && s.main.killed == "" && !s.main.over() {
		s.mu.Unlock()
		return fmt.Errorf("the main script is still running: kill it first, or let it call %s itself", kind)
	}
	r.result = &result{kind, text}
	s.mu.Unlock()
	_, err := s.e.w.Append(r.t.path+".result", map[string]any{"kind": kind, "text": text})
	s.scriptSaid(true)
	return err
}

// agentSettings are what an agent may choose for a child.
var agentSettings = map[string]bool{"backend": true, "model": true, "effort": true, "workdir": true, "compact_at": true}

func (e *Engine) sessionCommand(ctx context.Context, c *caller, args []string) (any, string, error) {
	if len(args) == 0 {
		return nil, "", usageError("session start|list|show|send|stop|name|path|hide|unhide|notify|approve|reject|connect|search ...")
	}
	word := args[0]
	rest, val, multi, err := flags(args[1:], "name", "path", "notify", "parent", "set", "under", "turns", "in", "max", "edit")
	switch word {
	case "send", "name", "path", "reject": // the rest is the person's text, dashes and all
		rest, val, err = args[1:], nil, nil
	}
	if err != nil {
		return nil, "", err
	}
	if word != "start" && word != "list" && word != "search" && len(rest) == 0 {
		return nil, "", usageError("session " + word + " S ...")
	}
	if c.s != nil {
		if err := e.mayUse(c.s, word, rest); err != nil {
			return nil, "", err
		}
	}
	tail := func() string {
		if len(rest) < 2 {
			return ""
		}
		return strings.Join(rest[1:], " ")
	}
	switch word {
	case "start":
		if err := known(val, "name", "path", "notify", "parent", "set"); err != nil {
			return nil, "", err
		}
		n := newSession{name: val["name"], path: val["path"], notify: val["notify"], message: strings.Join(rest, " "), from: "user"}
		if n.settings, err = pairs(multi["set"]); err != nil {
			return nil, "", err
		}
		if val["parent"] != "" {
			if c.s != nil {
				return nil, "", errors.New("--parent is for the user; your children are yours anyway")
			}
			if n.parent, err = e.session(val["parent"]); err != nil {
				return nil, "", err
			}
		}
		if c.s != nil {
			n.parent, n.from = c.s, "session"
			if err := e.mayHaveChild(c.s); err != nil {
				return nil, "", err
			}
			for k := range n.settings {
				if !agentSettings[k] {
					return nil, "", fmt.Errorf("the setting %s is for the user to choose", k)
				}
			}
		}
		if n.parent != nil && n.notify == "" {
			n.notify = n.parent.id // a child reports to its parent
		}
		if n.notify == "parent" && n.parent != nil {
			n.notify = n.parent.id
		}
		s, err := e.startSession(n)
		if err != nil {
			return nil, "", err
		}
		return map[string]string{"id": s.id}, s.id, nil
	case "list":
		if err := known(val, "all", "under"); err != nil {
			return nil, "", err
		}
		return e.listSessions(c, val["all"] != "", cleanPath(val["under"]))
	case "search":
		if err := known(val, "in", "max"); err != nil {
			return nil, "", err
		}
		text := strings.Join(rest, " ")
		if text == "" {
			return nil, "", usageError("session search TEXT [--in S] [--max N]")
		}
		limit := 50
		if val["max"] != "" {
			if limit, err = strconv.Atoi(val["max"]); err != nil || limit < 1 {
				return nil, "", errors.New("--max needs a number above 0")
			}
		}
		hits, err := e.Search(ctx, text, val["in"], limit)
		if err != nil {
			return nil, "", err
		}
		var b strings.Builder
		for _, h := range hits {
			fmt.Fprintf(&b, "%s  %s  %s\n    %s\n", h.Session, h.Where, h.Time.Local().Format("2006-01-02 15:04"), h.Context)
		}
		if len(hits) == 0 {
			b.WriteString("Nothing found.")
		}
		return hits, b.String(), nil
	}

	s, err := e.session(rest[0])
	if err != nil {
		return nil, "", err
	}
	switch word {
	case "show":
		n := 5
		if val["turns"] != "" {
			if n, err = strconv.Atoi(val["turns"]); err != nil || n < 0 {
				return nil, "", errors.New("--turns needs a number")
			}
		}
		return e.showSession(s, n)
	case "send":
		if strings.TrimSpace(tail()) == "" {
			return nil, "", usageError("session send S TEXT")
		}
		m := message{from: "user", text: tail()}
		if c.s != nil {
			m.from, m.source = "session", c.s.path
		}
		return nil, "", s.send(m)
	case "stop":
		if !s.stop() {
			return nil, s.id + " was not running.", nil
		}
		return nil, s.id + " is being stopped.", nil
	case "name":
		_, err := s.append("name", oneLine(tail(), 200))
		return nil, "", err
	case "path":
		_, err := s.append("path", cleanPath(tail()))
		return nil, "", err
	case "hide":
		if o := store.Obj(e.w.Latest(), s.path); o != nil && o.Removed() {
			return nil, "", nil
		}
		_, err := e.w.Remove(s.path)
		return nil, "", err
	case "unhide":
		if o := store.Obj(e.w.Latest(), s.path); o != nil && !o.Removed() {
			return nil, "", nil
		}
		_, err := e.w.Restore(s.path)
		return nil, "", err
	case "notify":
		if len(rest) != 2 {
			return nil, "", usageError("session notify S person|S2|none")
		}
		item, err := e.notifyItem(rest[1])
		if err != nil {
			return nil, "", err
		}
		_, err = s.append("notify", item)
		return nil, "", err
	case "approve":
		return nil, "", s.decide(ctx, decision{ok: true, script: val["edit"]})
	case "reject":
		return nil, "", s.decide(ctx, decision{reason: tail()})
	case "connect":
		conn, err := s.connect(ctx)
		if err != nil {
			return nil, "", err
		}
		return map[string]string{"workdir": conn.Workdir, "folder": conn.Dir}, "Connected. Scripts start in " + conn.Workdir + "; this session's files are in " + conn.Dir + ".", nil
	}
	return nil, "", fmt.Errorf("no command session %q; see help", word)
}

// mayUse checks what a session's script may do with sessions.
func (e *Engine) mayUse(s *session, word string, rest []string) error {
	set := s.settings()
	mine := func() bool {
		if len(rest) == 0 {
			return false
		}
		t, err := e.session(rest[0])
		return err == nil && t.parent == s.path
	}
	switch word {
	case "start":
		if set.on("allow.start") {
			return nil
		}
	case "send", "stop", "notify":
		if set.on("allow.start") {
			if mine() {
				return nil
			}
			return errors.New("not allowed: that is not a session you started")
		}
	case "list", "search":
		if set.on("allow.search") {
			return nil
		}
	case "show":
		if set.on("allow.search") || set.on("allow.start") && mine() {
			return nil
		}
	default:
		return fmt.Errorf("session %s is for the user only", word)
	}
	return errNotAllowed
}

// mayHaveChild checks the limits on children.
func (e *Engine) mayHaveChild(s *session) error {
	set := s.settings()
	if int64(s.depth) >= set.num("children.depth") {
		return errors.New("not allowed: a session at this depth can't start children")
	}
	n := int64(0)
	l := store.List(e.w.Latest(), "sessions")
	if l == nil {
		return nil
	}
	err := l.Range(uint64(0), l.Len(), func(_ uint64, item any) error {
		if o, ok := item.(*trak.Object); ok {
			if v := store.Values(o); v["parent"] == s.path && v["audits"] == "" {
				n++
			}
		}
		return nil
	})
	if err == nil && n >= set.num("children.max") {
		err = fmt.Errorf("not allowed: you have %d children, the most allowed", n)
	}
	return err
}

type sessionLine struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	State  string `json:"state"`
	Detail string `json:"detail"`
	Parent string `json:"parent,omitempty"`
	Turns  int    `json:"turns"`
	Hidden bool   `json:"hidden,omitempty"`
}

func lineOf(o *trak.Object) sessionLine {
	st := store.LastValues(o, "state")
	return sessionLine{ID: pathID(o.Path()), Name: store.Text(o, "name"), Path: store.Text(o, "path"), State: st["state"], Detail: st["detail"],
		Parent: pathID(store.Text(o, "parent")), Turns: store.Len(o, "turns"), Hidden: o.Removed()}
}

func under(path, folder string) bool {
	return folder == "" || path == folder || strings.HasPrefix(path, folder+"/")
}

func (e *Engine) listSessions(c *caller, all bool, folder string) (any, string, error) {
	out := []sessionLine{}
	l := store.List(e.w.Latest(), "sessions")
	var b strings.Builder
	if l != nil {
		add := func(_ uint64, item any) error {
			o, ok := item.(*trak.Object)
			if !ok {
				return nil
			}
			s := lineOf(o)
			if !under(s.Path, folder) {
				return nil
			}
			out = append(out, s)
			where := s.Name
			if s.Path != "" {
				where = s.Path + "/" + s.Name
			}
			note := ""
			if s.Parent != "" {
				note += ", child of " + s.Parent
			}
			if s.Hidden {
				note += ", hidden"
			}
			if c.s != nil && s.ID == c.s.id {
				note += ", this is you"
			}
			fmt.Fprintf(&b, "%-6s %-10s %5d turns  %s%s\n", s.ID, s.State, s.Turns, where, note)
			return nil
		}
		var err error
		if all {
			err = l.RangeAll(0, l.Count(), add)
		} else {
			err = l.Range(0, l.Len(), add)
		}
		if err != nil {
			return nil, "", err
		}
	}
	if len(out) == 0 {
		return out, "No sessions.", nil
	}
	return out, b.String(), nil
}

func (e *Engine) showSession(s *session, turns int) (any, string, error) {
	view := e.w.Latest()
	o := store.Obj(view, s.path)
	if o == nil {
		return nil, "", fmt.Errorf("there is no session %s", s.id)
	}
	line := lineOf(o)
	type shown struct {
		Turn    int    `json:"turn"`
		Kind    string `json:"kind"`
		Message string `json:"message,omitempty"`
		Summary string `json:"summary,omitempty"`
		Chat    string `json:"chat,omitempty"`
		Result  string `json:"result,omitempty"`
	}
	list := []shown{}
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\nstate: %s %s\n", line.ID, line.Name, line.State, line.Detail)
	if l := store.List(o, "turns"); l != nil {
		from := uint64(0)
		if l.Len() > uint64(turns) {
			from = l.Len() - uint64(turns)
		}
		err := l.Range(from, l.Len(), func(m uint64, item any) error {
			t, ok := item.(*trak.Object)
			if !ok {
				return nil
			}
			x := shown{Turn: int(m), Kind: store.Text(t, "kind"), Message: store.Text(t, "message"), Chat: chatOf(t, 1<<20)}
			x.Summary = store.LastValues(t, "reply")["summary"]
			if res := store.LastValues(t, "result"); res["kind"] != "" {
				x.Result = res["kind"] + ": " + res["text"]
			}
			list = append(list, x)
			fmt.Fprintf(&b, "\n%d %s  %s\n", x.Turn, x.Kind, x.Summary)
			for _, part := range []struct{ name, text string }{{"message", x.Message}, {"chat", x.Chat}, {"", x.Result}} {
				if part.text == "" {
					continue
				}
				if part.name != "" {
					part.text = part.name + ": " + part.text
				}
				b.WriteString("  " + strings.ReplaceAll(strings.TrimRight(part.text, "\n"), "\n", "\n  ") + "\n")
			}
			return nil
		})
		if err != nil {
			return nil, "", err
		}
	}
	return map[string]any{"session": line, "turns": list}, b.String(), nil
}

// chatOf joins a turn's chat lines, at most max bytes.
func chatOf(t *trak.Object, max int) string {
	l := store.List(t, "chat")
	if l == nil || l.Len() == 0 {
		return ""
	}
	var parts []string
	size := 0
	l.Range(0, l.Len(), func(_ uint64, item any) error {
		if leaf, ok := item.(trak.Leaf); ok && size < max {
			b, _ := leaf.Head(max - size)
			size += len(b)
			parts = append(parts, strings.ToValidUTF8(string(b), ""))
		}
		return nil
	})
	return strings.Join(parts, "\n")
}

func (e *Engine) taskCommand(ctx context.Context, c *caller, args []string) (any, string, error) {
	const usage = usageError("task list S | task show S N | task start TITLE | task complete TEXT")
	if len(args) == 0 {
		return nil, "", usage
	}
	word, args := args[0], args[1:]
	switch word {
	case "start", "complete":
		if c.s == nil {
			return nil, "", fmt.Errorf("task %s only works in a session's script", word)
		}
		if word == "start" {
			turn := c.s.lastTurn()
			if r := c.script(); r != nil {
				turn = r.t.n
			}
			doc, err := c.s.startTask(ctx, strings.Join(args, " "), turn)
			return map[string]string{"document": doc}, doc, err
		}
		n, args := taskNumber(args)
		text, err := c.s.completeTask(ctx, n, strings.Join(args, " "))
		return nil, text, err
	case "list", "show":
		s := c.s
		if s == nil {
			if len(args) == 0 {
				return nil, "", usage
			}
			var err error
			if s, err = e.session(args[0]); err != nil {
				return nil, "", err
			}
			args = args[1:]
		}
		type line struct {
			N        int    `json:"n"`
			Title    string `json:"title"`
			Document string `json:"document"`
			State    string `json:"state"`
			Text     string `json:"text"`
			Audit    string `json:"audit,omitempty"`
		}
		out := []line{}
		l := store.List(e.w.Latest(), s.path+".tasks")
		if l != nil {
			l.Range(0, l.Len(), func(m uint64, item any) error {
				if o, ok := item.(*trak.Object); ok {
					v, st := store.Values(o), store.LastValues(o, "status")
					out = append(out, line{int(m), v["title"], v["document"], st["state"], st["text"], pathID(st["audit"])})
				}
				return nil
			})
		}
		var b strings.Builder
		if word == "list" {
			for _, t := range out {
				fmt.Fprintf(&b, "%3d  %-10s %s  (%s)\n", t.N, t.State, t.Title, t.Document)
			}
			if len(out) == 0 {
				b.WriteString("No tasks.")
			}
			return out, b.String(), nil
		}
		if len(args) != 1 {
			return nil, "", usage
		}
		for _, t := range out {
			if strconv.Itoa(t.N) == args[0] {
				return t, fmt.Sprintf("%s\nstate: %s\ndocument: %s\n\n%s", t.Title, t.State, t.Document, t.Text), nil
			}
		}
		return nil, "", fmt.Errorf("there is no task %s", args[0])
	}
	return nil, "", usage
}

func (e *Engine) settingsCommand(args []string) (any, string, error) {
	const usage = usageError("settings show [SCOPE] | settings set SCOPE KEY=VALUE... (SCOPE: defaults, global or a session)")
	if len(args) == 0 {
		return nil, "", usage
	}
	switch args[0] {
	case "show":
		scope := "defaults"
		if len(args) > 1 {
			scope = args[1]
		}
		defs, vals, err := e.SettingsAt(scope, 0)
		if err != nil {
			return nil, "", err
		}
		var b strings.Builder
		for _, d := range defs {
			v := vals[d.Key]
			if d.Kind == "text" {
				v = oneLine(v, 60)
			}
			fmt.Fprintf(&b, "%-20s %-12s %s\n", d.Key, v, d.Label)
		}
		return vals, b.String(), nil
	case "set":
		if len(args) < 3 {
			return nil, "", usage
		}
		set, err := pairs(args[2:])
		if err != nil {
			return nil, "", err
		}
		return nil, "", e.setSettings(args[1], set)
	}
	return nil, "", usage
}

func (e *Engine) backendCommand(ctx context.Context, args []string) (any, string, error) {
	const usage = usageError("backend list | kinds | add NAME KIND [OPTION=VALUE]... | remove NAME | login NAME METHOD [FIELD=VALUE]... | logout NAME")
	if len(args) == 0 {
		return nil, "", usage
	}
	word, args := args[0], args[1:]
	var b strings.Builder
	switch {
	case word == "list":
		all := e.Backends()
		for _, s := range all {
			def := ""
			if s.Default {
				def = " (default)"
			}
			fmt.Fprintf(&b, "%-16s %-8s %s%s\n", s.Name, s.State, s.Label, def)
			if s.Note != "" {
				fmt.Fprintf(&b, "%-16s %s\n", "", s.Note)
			}
		}
		return all, b.String(), nil
	case word == "kinds":
		all := e.Kinds()
		for _, k := range all {
			fmt.Fprintf(&b, "%s  %s\n", k.Name, k.Label)
			for _, f := range k.Options {
				fmt.Fprintf(&b, "    option %-10s %s\n", f.Name, f.Label)
			}
			for _, m := range k.Methods {
				fmt.Fprintf(&b, "    login %-11s %s\n", m.Name, m.Label)
			}
		}
		return all, b.String(), nil
	case word == "add" && len(args) >= 2:
		opts, err := pairs(args[2:])
		if err != nil {
			return nil, "", err
		}
		return nil, "", e.backends.add(args[0], args[1], opts)
	case word == "remove" && len(args) == 1:
		return nil, "", e.backends.remove(args[0])
	case word == "login" && len(args) >= 2:
		vals, err := pairs(args[2:])
		if err != nil {
			return nil, "", errors.New("login fields are FIELD=VALUE") // never echo what may be a secret
		}
		note, err := e.backends.login(ctx, args[0], args[1], vals)
		return nil, "Logged in. " + note, err
	case word == "logout" && len(args) == 1:
		return nil, "", e.backends.logout(args[0])
	}
	return nil, "", usage
}

// lastReason reads why a script was rejected.
func (s *session) lastReason(t *turn) string {
	return store.LastValues(store.Obj(s.e.w.Latest(), t.path), "launch")["reason"]
}

// Waiting returns the script that waits for approval in a session, if any.
func (e *Engine) Waiting(id string) (turn int, script string, ok bool) {
	s, err := e.session(id)
	if err != nil {
		return 0, "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.approval == nil {
		return 0, "", false
	}
	return s.approval.Turn, s.approval.Script, true
}
