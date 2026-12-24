package bittle

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/internal/shell"
	"github.com/desx/bittle/internal/store"
)

// turn is one prompt and what comes of it.
type turn struct {
	n    int
	path string
	kind string
	msg  string // the messages in it
}

// trouble ends a run because something outside the session doesn't work.
type trouble struct{ detail string }

func (t *trouble) Error() string { return t.detail }

// newTurn records a prompt and adds it to the conversation. about is the turn
// of the running script for a watchdog or timeout turn, else -1.
func (s *session) newTurn(kind string, about int, prompt string, msgs []message, upTo uint64) (*turn, error) {
	by := "harness"
	var texts []string
	for _, m := range msgs {
		if by != "user" && m.from != "harness" {
			by = m.from
		}
		texts = append(texts, m.text)
	}
	v := map[string]any{"kind": kind, "by": by, "inbox": upTo, "prompt": prompt}
	if about >= 0 {
		v["about"] = about
	}
	t := &turn{kind: kind, msg: strings.Join(texts, "\n\n")}
	if len(texts) > 0 {
		v["message"] = t.msg
	}
	var err error
	if t.path, err = s.append("turns", v); err != nil {
		return nil, err
	}
	t.n = store.Index(t.path)
	s.addPrompt(prompt)
	s.mu.Lock()
	s.consumed = upTo
	s.received, s.bash = 0, 0
	s.liveTurns[t.n] = &liveTurn{}
	s.mu.Unlock()
	return t, nil
}

func (s *session) endTurn(t *turn) {
	s.mu.Lock()
	delete(s.liveTurns, t.n)
	s.mu.Unlock()
}

// loop runs turns until the agent says it is finished, something fails or ctx
// ends.
func (s *session) loop(ctx context.Context) outcome {
	fail := func(err error) outcome {
		var tr *trouble
		if errors.As(err, &tr) {
			return outcome{state: "trouble", detail: tr.detail, text: "trouble: " + tr.detail}
		}
		return outcome{state: "trouble", detail: err.Error(), text: "trouble: " + err.Error()}
	}
	if err := s.loadConversation(); err != nil {
		return fail(err)
	}
	s.setState("waiting", "", s.lastTurn())
	if err := s.reach(ctx); err != nil {
		return fail(err)
	}
	goOn := false // the last turn wants another one
	bad, count := 0, 0
	end := outcome{state: "idle"}
	for {
		msgs, loud, upTo := s.inbox()
		if loud {
			count = 0
		} else if !goOn {
			return end
		}
		set := s.settings()
		if n := set.num("limits.turns"); n > 0 && int64(count) >= n {
			return outcome{state: "idle", detail: fmt.Sprintf("stopped after %d turns", n), text: fmt.Sprintf("stopped after %d turns (the limit in its settings)", n)}
		}
		count++
		if s.compact && len(s.conv) > 0 {
			if err := s.compactNow(ctx); err != nil {
				return fail(err)
			}
		}
		kind, last := "auto", ""
		if len(s.conv) == 0 && s.document != "" {
			kind = "resume"
			if !loud {
				last = "[automated] Go on from there."
			}
		} else if loud {
			kind = "user"
		}
		t, err := s.newTurn(kind, -1, s.promptText(msgs, last), msgs, upTo)
		if err != nil {
			return fail(err)
		}
		r, err := s.think(ctx, t)
		if err != nil {
			s.endTurn(t)
			return fail(err)
		}
		if r.problem != "" {
			s.endTurn(t)
			s.hold(r.problem)
			goOn = true
			if bad++; int64(bad) >= max(1, set.num("limits.bad_replies")) {
				text := fmt.Sprintf("%d replies in a row could not be run", bad)
				return outcome{state: "idle", detail: text, text: text}
			}
			continue
		}
		bad = 0
		res, err := s.execute(ctx, t, r)
		s.endTurn(t)
		if err != nil {
			return fail(err)
		}
		goOn = res == nil
		if res != nil {
			end = outcome{state: "idle", detail: res.kind + ": " + oneLine(res.text, 200), text: res.kind + ": " + res.text}
		}
	}
}

// reach opens the run context, waiting out trouble if the settings say so.
func (s *session) reach(ctx context.Context) error {
	for {
		changed := s.e.backends.wait()
		_, err := s.connect(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return errStopped
		}
		set := s.settings()
		if !set.on("retry.wait") {
			return &trouble{"run context: " + err.Error()}
		}
		s.setState("trouble", "run context: "+err.Error(), s.lastTurn())
		if err := s.pause(ctx, set.duration("retry.every"), changed); err != nil {
			return err
		}
	}
}

// pause waits for d, for a change of settings or login, or for ctx. d of 0
// waits for a change only.
func (s *session) pause(ctx context.Context, d time.Duration, changed <-chan struct{}) error {
	var after <-chan time.Time
	if d > 0 {
		t := s.e.clock.NewTimer(d)
		defer t.Stop()
		after = t.C
	}
	select {
	case <-after:
	case <-changed:
	case <-ctx.Done():
		return errStopped
	}
	return nil
}

// reply is a checked answer of the model.
type reply struct {
	script  string
	level   int
	summary string
	problem string // why it isn't run, as told to the model
}

func (s *session) busyState(t *turn, state string) string {
	if t.kind == "watchdog" || t.kind == "timeout" {
		return "watchdog"
	}
	return state
}

// think gets the model's reply to the conversation and checks it.
func (s *session) think(ctx context.Context, t *turn) (*reply, error) {
	start := s.e.clock.Now()
	retries := 0
	var rep backend.Reply
	for {
		set := s.settings()
		name := set["backend"]
		changed := s.e.backends.wait()
		s.setState(s.busyState(t, "waiting"), "", t.n)
		s.mu.Lock()
		live := s.liveTurns[t.n]
		live.reply = nil
		s.mu.Unlock()
		started := false
		req := backend.Request{
			Model: set["model"], Effort: set["effort"],
			Messages: append([]backend.Message(nil), s.conv...),
			Meta: backend.Meta{Session: s.id, Turn: t.n, Kind: t.kind, Message: t.msg, Prefix: s.e.cfg.Prefix,
				Document: s.folder + "/" + documentDraft, Marker: documentMarker},
			Pace: func() float64 { return s.settings().seconds("pace.reply") },
		}
		var err error
		rep, err = s.e.backends.chat(ctx, name, req, func(text string) {
			if !started {
				started = true
				s.setState(s.busyState(t, "generating"), "", t.n)
			}
			s.mu.Lock()
			live.reply = append(live.reply, text...)
			s.mu.Unlock()
			s.tick()
		})
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil, errStopped
		}
		retries++
		var quota *backend.QuotaError
		var login *backend.LoginError
		wait := time.Duration(0)
		detail := name + ": " + err.Error()
		switch {
		case errors.As(err, &login):
			// Only a login helps. The session goes on by itself after it.
		case errors.As(err, &quota) && set.on("retry.wait"):
			wait = set.duration("retry.every")
			if left := time.Until(quota.Until); left > 0 {
				wait = time.Duration(float64(left) * s.e.clock.Scale()) // Until is real time
			}
		case quota == nil && retries <= 3:
			wait = time.Duration(1<<retries) * time.Second
			detail += "; trying again"
		case set.on("retry.wait"):
			wait = set.duration("retry.every")
		default:
			return nil, &trouble{detail}
		}
		s.setState("trouble", detail, t.n)
		if login != nil {
			s.notify("needs a login: " + name)
		}
		if err := s.pause(ctx, wait, changed); err != nil {
			return nil, err
		}
	}
	s.conv = append(s.conv, backend.Message{Role: "assistant", Text: rep.Text})
	if rep.Used <= 0 { // not reported: about four characters make a token
		for _, m := range s.conv {
			rep.Used += int64(len(m.Text)) / 4
		}
	}
	s.mu.Lock()
	s.used = rep.Used
	s.mu.Unlock()
	set := s.settings()
	if at := set.num("compact_at"); at > 0 && rep.Used > at {
		s.compact = true
	}

	r := &reply{script: unfence(rep.Text)}
	v := map[string]any{"text": rep.Text, "latency": s.e.clock.Since(start).Milliseconds(), "retries": retries, "used": rep.Used, "check": "ok"}
	if rep.Limit > 0 {
		v["limit"] = rep.Limit
	}
	var ok bool
	if r.level, r.summary, ok = parseStart(r.script, s.e.cfg.Prefix); !ok {
		v["check"] = "no_start"
		r.problem = refusal("no_start", "", s.e.cfg.Prefix)
	} else {
		v["level"], v["summary"] = r.level, oneLine(r.summary, 300)
		err := s.withConn(ctx, func(c *shell.Conn) error {
			problem, err := c.Check(ctx, r.script)
			if err == nil && problem != "" {
				v["check"], v["error"] = "syntax", problem
				r.problem = refusal("syntax", problem, s.e.cfg.Prefix)
			}
			return err
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, errStopped
			}
			return nil, &trouble{"run context: " + err.Error()}
		}
	}
	if _, err := s.e.w.Append(t.path+".reply", v); err != nil {
		return nil, err
	}
	return r, nil
}

func refusal(check, problem, cmd string) string {
	if check == "no_start" {
		return fmt.Sprintf("[automated] Your reply was not run: it does not begin with the start call. The first command must be\n\n%s start LEVEL \"what you are about to do\"\n\nwith a LEVEL from 1 to 4. Reply with a bash script only.", cmd)
	}
	return "[automated] Your reply was not run: bash -n found a syntax error.\n\n" + problem + "\n\nReply with the corrected script, all of it."
}

func rejection(reason string) string {
	if reason == "" {
		return "[automated] The user looked at your script and rejected it. It was not run. Ask what they want with chat and blocked, or try another way."
	}
	return "[automated] The user looked at your script and rejected it. It was not run. Their reason:\n" + reason
}

var fence = regexp.MustCompile("(?s)^\\s*```[a-z]*[ \t]*\r?\n(.*?)\r?\n?```\\s*$")

// unfence takes a script out of a code fence that wraps the whole reply.
func unfence(text string) string {
	if m := fence.FindStringSubmatch(text); m != nil && !strings.Contains(m[1], "```") {
		text = m[1]
	}
	return strings.ReplaceAll(text, "\r\n", "\n")
}

// parseStart reads the start call, which must be the first command. A reply
// that is only a done or blocked call needs none: it counts as level 1.
func parseStart(script, cmd string) (level int, summary string, ok bool) {
	if word, only := onlyEnds(script, cmd); only {
		return 1, word, true
	}
	for _, line := range strings.Split(script, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rest, found := strings.CutPrefix(line, cmd+" start ")
		if !found {
			return 0, "", false
		}
		rest = strings.TrimSpace(rest)
		if rest == "" || rest[0] < '1' || rest[0] > '4' || len(rest) < 3 || rest[1] != ' ' && rest[1] != '\t' {
			return 0, "", false
		}
		summary = firstWords(strings.TrimSpace(rest[2:]))
		return int(rest[0] - '0'), summary, summary != ""
	}
	return 0, "", false
}

// firstWords reads the summary as the shell would, near enough: a quoted
// word, or everything up to the next command.
func firstWords(s string) string {
	if s == "" {
		return ""
	}
	if q := s[0]; q == '"' || q == '\'' {
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			switch {
			case s[i] == q && q == '\'' && strings.HasPrefix(s[i:], `'\''`):
				b.WriteByte('\'')
				i += 3
			case s[i] == q:
				return b.String()
			case s[i] == '\\' && q == '"' && i+1 < len(s):
				i++
				b.WriteByte(s[i])
			default:
				b.WriteByte(s[i])
			}
		}
		return b.String() // the quote goes on in the next line
	}
	for _, stop := range []string{";", "&&", "||", " #", "|"} {
		s, _, _ = strings.Cut(s, stop)
	}
	return strings.TrimSpace(s)
}

// onlyEnds says if a script is one call of done or blocked and nothing else:
// one quoted text, or one line with no other command in it.
func onlyEnds(script, cmd string) (word string, ok bool) {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(script), "\n") {
		if l := strings.TrimSpace(line); l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, line)
		}
	}
	rest := strings.TrimSpace(strings.Join(lines, "\n"))
	for _, w := range []string{"done", "blocked"} {
		if text, found := strings.CutPrefix(rest, cmd+" "+w+" "); found {
			word, rest = w, strings.TrimSpace(text)
			break
		}
	}
	if word == "" || rest == "" {
		return "", false
	}
	if q := rest[0]; (q == '"' || q == '\'') && len(rest) > 1 && rest[len(rest)-1] == q {
		inner := rest[1 : len(rest)-1]
		if q == '\'' {
			return word, !strings.Contains(inner, "'")
		}
		return word, !strings.ContainsAny(inner, "`$") && !strings.Contains(strings.ReplaceAll(inner, `\"`, ""), `"`)
	}
	return word, !strings.ContainsAny(rest, ";&|`$<>()\n\"'")
}
