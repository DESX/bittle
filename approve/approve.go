// Package approve is approval mode: a host.Gate that holds each job until a
// person approves it, edits it or rejects it, through the module's
// http.Handler and its widget <bittle-approve session="N">. An edit is checked
// with bash -n first. Each decision is recorded in the session's approvals
// list. The agent has no door to it: no command, nothing in a program's
// environment (ARCHITECTURE.md, principle 5).
package approve

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"os"
	"os/exec"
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
	// Bash is the bash that checks an edit of session s with bash -n, the one
	// its programs run with (shell.LocalBash for a run on this machine); ""
	// checks none, and the widget says the edit is not checked: for a run
	// context with hops, whose bash is at the far end. Asked with On. nil:
	// bash on PATH for every session.
	Bash func(s *host.Session) string
}

// Pending is a job that waits for the person.
type Pending struct {
	Session int    `json:"session"`
	Prompt  int    `json:"prompt"`  // the prompt its reply answers, from 1: what a decision names
	Program int    `json:"program"` // the number it gets if it runs
	Text    string `json:"text"`
	Since   int64  `json:"since"`   // ms since 1970
	Checked bool   `json:"checked"` // an edit is checked with bash -n
	bash    string
	answer  chan Decision
}

// Decision is the person's answer.
type Decision struct {
	Decision string `json:"decision"` // approve, edit or reject
	Text     string `json:"text"`     // edit: what runs instead
	Reason   string `json:"reason"`   // reject: told to the model
}

// Record is an item of the approvals list, as the module writes it and its
// history endpoint reads it.
type Record struct {
	Prompt   int    `json:"prompt"`
	Program  int    `json:"program"`
	Proposed string `json:"proposed"`
	Decision string `json:"decision"`
	Ran      string `json:"ran"`
	Reason   string `json:"reason"`
	Time     int64  `json:"time"`
}

// checkTimeout bounds an edit's syntax check.
var checkTimeout = 10 * time.Second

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
	bash := "bash"
	if a.o.Bash != nil {
		bash = a.o.Bash(s)
	}
	prompt, n := s.Held()
	p := &Pending{Session: s.Number(), Prompt: prompt, Program: n, Text: program, Since: time.Now().UnixMilli(),
		Checked: bash != "", bash: bash, answer: make(chan Decision, 1)}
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
	err := s.Append("approvals", Record{Prompt: prompt, Program: n, Proposed: program,
		Decision: d.Decision, Ran: d.Text, Reason: d.Reason, Time: time.Now().UnixMilli()})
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

// SyntaxError refuses an edit that bash -n does not take; nothing ran.
type SyntaxError struct{ Bash string } // what bash said

func (e *SyntaxError) Error() string { return "the edit was not run: " + e.Bash }

// Decide gives the person's decision for session n's job of prompt; a
// decision for any other is refused, as is an edit with a syntax error (a
// *SyntaxError), and the job still waits. An edit that changes nothing is an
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
	p := a.pending[n]
	a.mu.Unlock()
	if p == nil || p.Prompt != prompt {
		return errGone
	}
	if d.Decision == "edit" && d.Text == p.Text {
		d.Decision = "approve"
	}
	if d.Decision != "edit" {
		d.Text = ""
	} else if err := check(p.bash, d.Text); err != nil {
		return err
	}
	if d.Decision != "reject" {
		d.Reason = ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending[n] != p {
		return errGone
	}
	p.answer <- d // buffered, and sent once: the job no longer waits
	delete(a.pending, n)
	return nil
}

// check reads program with bash -n, which runs none of it, from stdin, as
// the runner's bash reads a script. BASH_ENV and ENV are emptied, so no
// file runs either, and extglob is on, so a program that turns it on parses
// as it will when it runs. It takes checkTimeout at most: then bash, and on
// unix its process group, is killed. What a wrapper named bash left running
// is waited for a second, then its output is no longer read.
func check(bash, program string) error {
	if bash == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, bash, "-O", "extglob", "-n")
	group(c)
	c.WaitDelay = time.Second
	var out bytes.Buffer
	c.Stdin, c.Stderr, c.Env = strings.NewReader(program), &out, append(os.Environ(), "BASH_ENV=", "ENV=")
	if err := c.Run(); err != nil && (ctx.Err() != nil || !errors.Is(err, exec.ErrWaitDelay)) {
		msg := strings.TrimSpace(out.String())
		if ctx.Err() != nil || msg == "" {
			msg = "bash -n could not check it: " + err.Error()
		}
		return &SyntaxError{Bash: msg[:min(len(msg), 4096)]}
	}
	return nil
}
