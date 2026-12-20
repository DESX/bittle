package bittle

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle/internal/shell"
	"github.com/desx/bittle/internal/store"
)

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

// startTask creates a task and its document, and returns the document's path.
func (s *session) startTask(ctx context.Context, title string, turn int) (string, error) {
	title = oneLine(title, 200)
	if title == "" {
		return "", errors.New("a task needs a title")
	}
	slug := strings.Trim(notSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	s.e.setMu.Lock() // so that two tasks don't get one number
	defer s.e.setMu.Unlock()
	n := store.Len(s.e.w.Latest(), s.path+".tasks")
	name := fmt.Sprintf("tasks/%d-%s.md", n, slug)
	if err := s.withConn(ctx, func(c *shell.Conn) error {
		return c.WriteFile(ctx, name, "# "+title+"\n\n", true)
	}); err != nil {
		return "", err
	}
	doc := s.folder + "/" + name
	path, err := s.append("tasks", map[string]any{"title": title, "document": doc, "turn": turn})
	if err != nil {
		return "", err
	}
	_, err = s.e.w.Append(path+".status", map[string]any{"state": "open"})
	return doc, err
}

// openTask finds the task to complete: the numbered one, or the latest that
// is open or was sent back.
func (s *session) openTask(number int) (*trak.Object, error) {
	l := store.List(s.e.w.Latest(), s.path+".tasks")
	if l == nil || l.Len() == 0 {
		return nil, errors.New("there is no task; start one with: task start TITLE")
	}
	open := func(o *trak.Object) bool {
		st := store.LastValues(o, "status")["state"]
		return st == "open" || st == "returned"
	}
	if number >= 0 {
		x, err := l.Item(int64(number))
		o, _ := x.(*trak.Object)
		if err != nil || o == nil {
			return nil, fmt.Errorf("there is no task %d", number)
		}
		if !open(o) {
			return nil, fmt.Errorf("task %d is not open", number)
		}
		return o, nil
	}
	for i := int64(l.Count()) - 1; i >= 0; i-- {
		x, err := l.Item(i)
		if o, ok := x.(*trak.Object); err == nil && ok && open(o) {
			return o, nil
		}
	}
	return nil, errors.New("no task is open")
}

// completeTask records the agent's claim and, if the settings ask for it,
// starts the audit.
func (s *session) completeTask(ctx context.Context, number int, claim string) (string, error) {
	if strings.TrimSpace(claim) == "" {
		return "", errors.New("say what was done and why it is complete")
	}
	task, err := s.openTask(number)
	if err != nil {
		return "", err
	}
	v := store.Values(task)
	state := map[string]any{"state": "complete", "text": claim}
	name := strings.TrimPrefix(v["document"], s.folder+"/")
	err = s.withConn(ctx, func(c *shell.Conn) error {
		doc, ok, err := c.ReadFile(ctx, name, maxDocument)
		if ok {
			state["document"] = doc
		}
		return err
	})
	if err != nil {
		return "", err
	}
	if _, err := s.e.w.Append(task.Path()+".status", state); err != nil {
		return "", err
	}
	set := s.settings()
	if !set.on("audit") {
		return "Recorded: the task is complete.", nil
	}
	rounds := int64(0)
	if l := store.List(task, "status"); l != nil {
		l.Range(0, l.Len(), func(_ uint64, item any) error {
			if o, ok := item.(*trak.Object); ok && store.Text(o, "state") == "auditing" {
				rounds++
			}
			return nil
		})
	}
	if rounds >= set.num("audit_rounds") {
		_, err := s.e.w.Append(task.Path()+".status", map[string]any{"state": "unaudited", "text": fmt.Sprintf("Not audited again: it had %d audits, the most allowed.", rounds)})
		return "Recorded: the task is complete. It was audited as often as allowed.", err
	}
	// The audit session starts at once, so the status must come first; it
	// names the session afterwards.
	if _, err := s.e.w.Append(task.Path()+".status", map[string]any{"state": "auditing"}); err != nil {
		return "", err
	}
	a, err := s.e.startSession(newSession{
		name: "Audit: " + v["title"], parent: s, audits: task.Path(), from: "harness",
		settings: map[string]string{"audit": "off", "allow.start": "off", "approval": set["approval"]},
		message:  fill(set["prompts.audit"], "cmd", s.e.cfg.Prefix, "title", v["title"], "doc", v["document"], "claim", claim),
	})
	if err != nil {
		s.e.w.Append(task.Path()+".status", map[string]any{"state": "unaudited", "text": "The audit could not start: " + err.Error()})
		return "", err
	}
	return fmt.Sprintf("Recorded. Session %s audits the task now. You will get a message only if it sends the task back, so you can call done.", a.id), nil
}

// auditing reports whether an audit of one of the session's tasks is under way.
func (s *session) auditing() bool {
	l := store.List(s.e.w.Latest(), s.path+".tasks")
	if l == nil {
		return false
	}
	for i := int64(l.Count()) - 1; i >= 0; i-- {
		x, err := l.Item(i)
		if o, ok := x.(*trak.Object); err == nil && ok && store.LastValues(o, "status")["state"] == "auditing" {
			return true
		}
	}
	return false
}

// giveVerdict ends an audit: accepted, returned or fixed.
func (e *Engine) giveVerdict(audit *session, state, text string) error {
	audit.mu.Lock()
	given := audit.verdict
	audit.verdict = true
	audit.mu.Unlock()
	task := store.Obj(e.w.Latest(), audit.audits)
	if given || task == nil || store.LastValues(task, "status")["state"] != "auditing" {
		return errors.New("this audit has its verdict already")
	}
	if _, err := e.w.Append(audit.audits+".status", map[string]any{"state": state, "text": text, "audit": audit.path}); err != nil {
		return err
	}
	owner, err := e.session(pathID(audit.parent))
	if err != nil {
		return err
	}
	title := store.Text(task, "title")
	var m message
	switch state {
	case "returned":
		m.text = fmt.Sprintf("The audit of your task %q sent it back. Fix this, then declare the task complete again:\n\n%s", title, text)
	case "fixed":
		m.text, m.quiet = fmt.Sprintf("The audit of your task %q found something, fixed it and accepted the task:\n\n%s", title, text), true
	case "accepted":
		m.text, m.quiet = fmt.Sprintf("The audit accepted your task %q:\n\n%s", title, text), true
	default:
		m.text, m.quiet = fmt.Sprintf("The audit of your task %q ended without a verdict.", title), true
	}
	m.from = "harness"
	if err := owner.send(m); err != nil {
		return err
	}
	if m.quiet {
		owner.settle(fmt.Sprintf("task %q %s", title, state))
	}
	return nil
}

// settle ends the wait for an audit: the session is idle now, and whoever
// wanted to hear that does.
func (s *session) settle(text string) {
	s.mu.Lock()
	waiting := !s.running && s.state == "auditing" && !s.auditing()
	if waiting {
		s.state = "idle" // only one caller settles it
	}
	s.mu.Unlock()
	if waiting {
		s.setState("idle", text, s.lastTurn())
		s.notify(text)
	}
}

// auditEnded is called when an audit session stops. One that gave no verdict
// leaves the task unaudited.
func (e *Engine) auditEnded(audit *session) {
	audit.mu.Lock()
	given := audit.verdict
	audit.mu.Unlock()
	if given || e.ctx.Err() != nil {
		return
	}
	if err := e.giveVerdict(audit, "unaudited", "The audit session stopped without a verdict."); err != nil {
		e.logf("%s: audit: %v", audit.id, err)
	}
}

// taskNumber takes a leading number off the arguments of task complete.
func taskNumber(args []string) (int, []string) {
	if len(args) > 1 {
		if n, err := strconv.Atoi(args[0]); err == nil && n >= 0 {
			return n, args[1:]
		}
	}
	return -1, args
}
