// Package approve is approval mode: a host.Gate that holds each job until a
// person approves it, edits it or rejects it, through the module's
// http.Handler and its widget <bittle-approve session="N">. Each decision is
// recorded in the session's approvals list. The agent has no door to it: no
// command, nothing in a program's environment (ARCHITECTURE.md, principle 5).
package approve

import (
	"context"
	"embed"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/desx/bittle/host"
)

// Widgets holds approve.js and approve.css, for widgets.Handler.
//
//go:embed approve.js approve.css
var Widgets embed.FS

// Options are the application's choices.
type Options struct {
	// On says whether approval mode is on for a session; it is asked for each
	// job, off the loop, and may read settings. nil: Default for every session.
	On      func(s *host.Session) bool
	Default bool
}

// Pending is a job that waits for the person.
type Pending struct {
	Session int    `json:"session"`
	Prompt  int    `json:"prompt"`  // the prompt its reply answers, from 1: what a decision names
	Program int    `json:"program"` // the number it gets if it runs
	Text    string `json:"text"`
	Since   int64  `json:"since"` // ms since 1970
	answer  chan Decision
}

// Decision is the person's answer.
type Decision struct {
	Decision string `json:"decision"` // approve, edit or reject
	Text     string `json:"text"`     // edit: what runs instead
	Reason   string `json:"reason"`   // reject: told to the model
}

// MaxReason bounds a rejection's reason, which goes into a prompt.
const MaxReason = 4096

// Approve holds the jobs that wait, one a session at most, in memory: after a
// restart the host asks the gate again (ARCHITECTURE.md, 3.2).
type Approve struct {
	o       Options
	mu      sync.Mutex
	pending map[int]*Pending
}

func New(o Options) *Approve {
	return &Approve{o: o, pending: map[int]*Pending{}}
}

const schemaSession = "  approvals: list(approval),     # approve: the person's decisions on held jobs\n"

const schemaTypes = `
# A job held for the person, and what they decided. Stop is no decision.
object approval {
  prompt: num,                    # the prompt its reply answers, from 1
  program: num,                   # the number it ran as, or would have
  proposed: text,                 # the agent's program
  decision: enum(approve, edit, reject),
  ran: text = "",                 # edit: the program that ran instead
  reason: text = "",              # reject: what the model was told
  time: num,                      # ms since 1970
}
`

// Module adds the approvals list; it has no commands and no prompt.
func (a *Approve) Module() host.Module {
	return host.Module{Name: "approve", Session: schemaSession, Types: schemaTypes}
}

// Gate is the host.Gate. It waits for a decision or the context's end.
func (a *Approve) Gate(ctx context.Context, s *host.Session, program string) (string, bool, error) {
	on := a.o.Default
	if a.o.On != nil {
		on = a.o.On(s)
	}
	if !on {
		return program, true, nil
	}
	prompt, n := s.Held()
	p := &Pending{Session: s.Number(), Prompt: prompt, Program: n, Text: program,
		Since: time.Now().UnixMilli(), answer: make(chan Decision, 1)}
	a.mu.Lock()
	a.pending[p.Session] = p
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.pending[p.Session] == p {
			delete(a.pending, p.Session)
		}
		a.mu.Unlock()
	}()
	var d Decision
	select {
	case d = <-p.answer:
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return "", false, ctx.Err() // stopped, which is no decision: the host tells the model
	}
	// Decide left Text only for an edit and Reason only for a rejection.
	err := s.Append("approvals", map[string]any{"prompt": prompt, "program": n, "proposed": program,
		"decision": d.Decision, "ran": d.Text, "reason": d.Reason, "time": time.Now().UnixMilli()})
	switch {
	case err != nil:
		return "", false, err // nothing runs that the record does not show
	case d.Decision == "reject":
		return d.Reason, false, nil
	case d.Decision == "edit":
		return d.Text, true, nil
	}
	return program, true, nil
}

// Waiting is the job that waits in session n, if one does.
func (a *Approve) Waiting(n int) (Pending, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.pending[n]; p != nil {
		return *p, true
	}
	return Pending{}, false
}

var errGone = errors.New("no such program waits for approval: it was decided, stopped, or never held")

// Decide gives the person's decision for session n's job of prompt; a
// decision for any other is refused. An edit that changes nothing is an
// approval.
func (a *Approve) Decide(n, prompt int, d Decision) error {
	switch {
	case d.Decision == "edit" && strings.TrimSpace(d.Text) == "":
		return errors.New("an edit needs the program to run")
	case d.Decision != "approve" && d.Decision != "edit" && d.Decision != "reject":
		return errors.New(`the decision is "approve", "edit" or "reject"`)
	case len(d.Reason) > MaxReason:
		return errors.New("the reason is too long")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.pending[n]
	if p == nil || p.Prompt != prompt {
		return errGone
	}
	if d.Decision == "edit" && d.Text == p.Text {
		d.Decision = "approve"
	}
	if d.Decision != "edit" {
		d.Text = ""
	}
	if d.Decision != "reject" {
		d.Reason = ""
	}
	p.answer <- d // buffered, and sent once: the job no longer waits
	delete(a.pending, n)
	return nil
}
