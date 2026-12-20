// Package rig is for testing: scenario files that drive an engine step by
// step, and a generator that writes big trak files directly.
package rig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/desx/bittle"
)

// ScenarioHelp describes scenario files.
const ScenarioHelp = `One step on each line; # starts a comment line.
  set KEY=VALUE...            change the default settings for new sessions
  global KEY=VALUE...         change the engine's settings
  new NAME [KEY=VALUE...]     start a session; it becomes the current one
  use NAME                    make another session the current one
  send TEXT                   send a message; send <<END takes the lines up to END
  settings KEY=VALUE...       change the current session's settings
  stop                        stop the current session
  approve / reject [REASON]   decide on the waiting script
  run COMMAND...              any command; $S is the current session's id, $NAME another's
  fails COMMAND...            the same, and it must fail
  wait STATE [SECONDS]        until the session is in this state (idle, trouble, approval, ...)
  wait turns N [SECONDS]      until it has N turns
  sleep SECONDS               in the engine's time
  expect state STATE
  expect turns OP N           OP is =, < or >
  expect KIND OP N            how many turns of a kind (user, auto, watchdog, timeout, resume, compact)
  expect text TEXT            some prompt, reply, output or chat line contains it
  expect no text TEXT
Waits are in real time and give up after 30 seconds if no other time is given.`

type scenario struct {
	e     *bittle.Engine
	out   io.Writer
	names map[string]string // name -> id
	cur   string
}

// Run runs a scenario file against a new engine. It stops at the first step
// that fails.
func Run(ctx context.Context, cfg bittle.Config, text string, out io.Writer) error {
	e, err := bittle.Open(cfg)
	if err != nil {
		return err
	}
	defer e.Close()
	s := &scenario{e: e, out: out, names: map[string]string{}}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		n, line := i+1, strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if head, mark, ok := strings.Cut(line, "<<"); ok && strings.TrimSpace(head) == "send" {
			var body []string
			mark = strings.TrimSpace(mark)
			for i++; i < len(lines) && strings.TrimSpace(lines[i]) != mark; i++ {
				body = append(body, lines[i])
			}
			if i == len(lines) {
				return fmt.Errorf("line %d: no line %s ends the message", n, mark)
			}
			line = "send " + strings.Join(body, "\n")
		}
		start := time.Now()
		err := s.step(ctx, line)
		first, _, _ := strings.Cut(line, "\n")
		if err != nil {
			fmt.Fprintf(out, "FAIL %4d  %s\n           %v\n", n, first, err)
			return fmt.Errorf("line %d failed", n)
		}
		fmt.Fprintf(out, "ok   %4d  %-60s %s\n", n, first, time.Since(start).Round(time.Millisecond))
	}
	return nil
}

func (s *scenario) command(ctx context.Context, args ...string) (string, error) {
	out, code := s.e.Command(ctx, args)
	if code != 0 {
		return out, errors.New(strings.TrimSpace(out))
	}
	return strings.TrimSpace(out), nil
}

func (s *scenario) step(ctx context.Context, line string) error {
	word, rest, _ := strings.Cut(line, " ")
	rest = strings.TrimSpace(rest)
	args := strings.Fields(rest)
	need := func() error {
		if s.cur == "" {
			return errors.New("there is no session yet; start one with new NAME")
		}
		return nil
	}
	var err error
	switch word {
	case "set":
		_, err = s.command(ctx, append([]string{"settings", "set", "defaults"}, args...)...)
		return err
	case "global":
		_, err = s.command(ctx, append([]string{"settings", "set", "global"}, args...)...)
		return err
	case "new":
		if len(args) == 0 {
			return errors.New("new NAME [KEY=VALUE...]")
		}
		c := []string{"session", "start", "--name", args[0]}
		for _, kv := range args[1:] {
			c = append(c, "--set", kv)
		}
		id, err := s.command(ctx, c...)
		if err == nil {
			s.names[args[0]], s.cur = id, id
		}
		return err
	case "use":
		id, ok := s.names[rest]
		if !ok {
			return fmt.Errorf("no session named %q", rest)
		}
		s.cur = id
		return nil
	case "run", "fails":
		words, err := shellWords(rest)
		if err != nil {
			return err
		}
		for i, w := range words {
			if name, ok := strings.CutPrefix(w, "$"); ok {
				if name == "S" {
					words[i] = s.cur
				} else if id := s.names[name]; id != "" {
					words[i] = id
				}
			}
		}
		out, err := s.command(ctx, words...)
		if word == "fails" {
			if err == nil {
				return errors.New("it did not fail")
			}
			return nil
		}
		if err == nil && out != "" {
			fmt.Fprintln(s.out, "           "+strings.ReplaceAll(out, "\n", "\n           "))
		}
		return err
	case "sleep":
		d, err := strconv.ParseFloat(rest, 64)
		if err != nil {
			return err
		}
		select {
		case <-time.After(time.Duration(d / s.e.Config().TimeScale * float64(time.Second))):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := need(); err != nil {
		return err
	}
	switch word {
	case "send":
		_, err = s.command(ctx, "session", "send", s.cur, rest)
	case "settings":
		_, err = s.command(ctx, append([]string{"settings", "set", s.cur}, args...)...)
	case "stop", "approve":
		_, err = s.command(ctx, "session", word, s.cur)
	case "reject":
		_, err = s.command(ctx, "session", "reject", s.cur, rest)
	case "wait":
		err = s.wait(ctx, args)
	case "expect":
		err = s.expect(ctx, rest)
	default:
		err = fmt.Errorf("no step %q", word)
	}
	return err
}

func (s *scenario) status() (state string, turns int, err error) {
	p, err := s.e.View("status", bittle.Query{Params: map[string]string{"session": s.cur}})
	if err != nil || len(p.Rows) == 0 {
		return "", 0, errors.Join(err, errors.New("no status"))
	}
	state, _ = p.Rows[0].Cells["state"].(string)
	t, err := s.e.View("turns", bittle.Query{Params: map[string]string{"session": s.cur}, N: 1})
	if err != nil {
		return "", 0, err
	}
	return state, t.Total, nil
}

func (s *scenario) wait(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("wait STATE [SECONDS] or wait turns N [SECONDS]")
	}
	want, turns := args[0], 0
	args = args[1:]
	if want == "turns" {
		if len(args) == 0 {
			return errors.New("wait turns N [SECONDS]")
		}
		var err error
		if turns, err = strconv.Atoi(args[0]); err != nil {
			return err
		}
		args = args[1:]
	}
	limit := 30.0
	if len(args) > 0 {
		var err error
		if limit, err = strconv.ParseFloat(args[0], 64); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(limit*float64(time.Second)))
	defer cancel()
	m, err := s.e.MomentOf(0)
	if err != nil {
		return err
	}
	sub := s.e.Appends(m.V)
	for {
		state, n, err := s.status()
		if err != nil {
			return err
		}
		// A message just sent is not idle, even if the loop has yet to begin.
		pending := false
		if want == "idle" && state == "idle" {
			if pending, err = s.pending(); err != nil {
				return err
			}
		}
		if turns > 0 && n >= turns || turns == 0 && state == want && !pending {
			return nil
		}
		if _, err := sub.Next(ctx); err != nil {
			return fmt.Errorf("gave up: the session is %s after %d turns", state, n)
		}
	}
}

func (s *scenario) pending() (bool, error) {
	p, err := s.e.View("status", bittle.Query{Params: map[string]string{"session": s.cur}})
	if err != nil || len(p.Rows) == 0 {
		return false, err
	}
	n, _ := p.Rows[0].Cells["pending"].(int)
	return n > 0, nil
}

func compare(got int, op, want string) error {
	n, err := strconv.Atoi(want)
	if err != nil {
		return err
	}
	ok := false
	switch op {
	case "=":
		ok = got == n
	case "<":
		ok = got < n
	case ">":
		ok = got > n
	default:
		return fmt.Errorf("%q is not =, < or >", op)
	}
	if !ok {
		return fmt.Errorf("it is %d", got)
	}
	return nil
}

func (s *scenario) expect(ctx context.Context, rest string) error {
	if text, ok := strings.CutPrefix(rest, "text "); ok {
		n, err := s.find(ctx, text)
		if err == nil && n == 0 {
			err = errors.New("not found")
		}
		return err
	}
	if text, ok := strings.CutPrefix(rest, "no text "); ok {
		n, err := s.find(ctx, text)
		if err == nil && n > 0 {
			err = errors.New("found")
		}
		return err
	}
	f := strings.Fields(rest)
	state, turns, err := s.status()
	switch {
	case err != nil:
		return err
	case len(f) == 2 && f[0] == "state":
		if state != f[1] {
			return fmt.Errorf("it is %s", state)
		}
		return nil
	case len(f) == 3 && f[0] == "turns":
		return compare(turns, f[1], f[2])
	case len(f) == 3:
		n := 0
		for from := 0; from < turns; from += 1000 {
			p, err := s.e.View("turns", bittle.Query{Params: map[string]string{"session": s.cur}, From: from, N: 1000})
			if err != nil {
				return err
			}
			for _, r := range p.Rows {
				if r.Cells["kind"] == f[0] {
					n++
				}
			}
		}
		return compare(n, f[1], f[2])
	}
	return errors.New("can't read this; see the help")
}

func (s *scenario) find(ctx context.Context, text string) (int, error) {
	out, err := s.command(ctx, "--json", "session", "search", "--in", s.cur, "--max", "1", text)
	if err != nil {
		return 0, err
	}
	var hits []json.RawMessage
	err = json.Unmarshal([]byte(out), &hits)
	return len(hits), err
}

// shellWords splits a line into words; quotes group, as in a shell.
func shellWords(line string) ([]string, error) {
	var out []string
	var b strings.Builder
	var quote byte
	in := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			b.WriteByte(c)
		case c == '\'' || c == '"':
			quote, in = c, true
		case c == ' ' || c == '\t':
			if in {
				out = append(out, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteByte(c)
			in = true
		}
	}
	if quote != 0 {
		return nil, errors.New("a quote is not closed")
	}
	if in {
		out = append(out, b.String())
	}
	return out, nil
}
