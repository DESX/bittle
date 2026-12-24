package history

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

// messagingSchema stands in for messaging's list: the agent's messages.
var messagingSchema = host.Module{Name: "messaging", Session: "  messages: list(text),\n"}

// schemaFile makes a record with the host's own schema and no session.
func schemaFile(t testing.TB, path string, modules ...host.Module) {
	t.Helper()
	h, err := host.Open(host.Options{File: path, Modules: modules,
		Spec: func(*host.Session) (host.Spec, error) { return host.Spec{}, fmt.Errorf("unused") }})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
}

// gen writes sessions into a record the way the host does (host/record.go):
// the same lists, the same fields, a program's file and end as its own
// lists. Each turn is a prompt, its reply, and the job it ran; some have a
// message of the user before them, a watchdog turn after them, or a
// compaction.
type gen struct {
	w     *trak.Writer
	clock time.Time
}

func newGen(t testing.TB, path string, modules ...host.Module) *gen {
	t.Helper()
	schemaFile(t, path, modules...)
	g := &gen{clock: time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)}
	var err error
	g.w, err = trak.OpenWriter(path, "", &trak.Options{Now: func() time.Time { return g.clock }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.w.Close() })
	return g
}

// sess is one session being written.
type sess struct {
	g                  *gen
	at                 string
	prompts, programs  int
	messages           bool // it has messaging's list
	compactEvery, turn int
}

func (g *gen) start(name string, messages bool) *sess {
	a, err := g.w.Append("sessions", map[string]any{})
	must(err)
	_, err = g.w.Append(a.Path+".name", name)
	must(err)
	return &sess{g: g, at: a.Path, messages: messages, compactEvery: 2500}
}

func (s *sess) add(list string, v any) trak.Append {
	s.g.clock = s.g.clock.Add(100 * time.Millisecond)
	a, err := s.g.w.Append(s.at+"."+list, v)
	must(err)
	return a
}

func (s *sess) event(kind string) {
	s.add("events", map[string]any{"kind": kind, "now": s.g.clock.UnixMilli()})
}

func (s *sess) prompt(kind, text string) {
	s.event("INFERENCE_DONE")
	s.add("kernel", map[string]any{"inference": kind})
	s.add("prompts", map[string]any{"kind": kind, "messages": false, "text": text})
	s.prompts++
}

func (s *sess) reply(use, text string) {
	s.add("replies", map[string]any{"prompt": s.prompts - 1, "use": use, "tokens": 1000 + s.prompts, "text": text})
}

func (s *sess) program(kind, text, out string) {
	s.add("programs", map[string]any{"kind": kind, "text": text})
	n := s.programs
	s.programs++
	file := fmt.Sprintf("/tmp/bittle/%s/%d.out", s.at, n+1)
	s.add(fmt.Sprintf("programs.%d.output", n), file)
	head, tail := out, out
	if len(out) > 2000 {
		head, tail = out[:2000], out[len(out)-2000:]
	}
	s.add(fmt.Sprintf("programs.%d.end", n), map[string]any{"how": "exit code 0", "code": 0, "seconds": 1,
		"bytes": len(out), "head": head, "tail": tail})
	s.event("OPERATIONAL_DONE")
}

// user sends a message, as the host records one.
func (s *sess) user(text string) {
	s.add("inbox", map[string]any{"source": "user", "text": text})
	s.event("INBOX")
}

// step writes one turn of the usual kind, and what goes with it.
func (s *sess) step() {
	s.turn++
	t := s.turn
	if t%5 == 1 {
		s.user(fmt.Sprintf("message %d of the user:\nplease do step %d", t, t))
	}
	if t%s.compactEvery == 0 {
		s.prompt("compaction", "the context is full")
		s.reply("notes", fmt.Sprintf("notes at turn %d:\nthe user wants all the steps", t))
	}
	script := fmt.Sprintf("bittle start 1 \"step %d\"\nfor i in 1 2 3; do echo step %d $i; done\n%s", t, t, strings.Repeat("# filler\n", 8))
	s.prompt("operational", fmt.Sprintf("Program %d ended after 1 s, exit code 0. Its output:\n%s", s.programs, strings.Repeat("output line\n", 20)))
	s.reply("run", script)
	if s.messages {
		s.add("messages", fmt.Sprintf("step %d", t))
	}
	s.program("job", script, fmt.Sprintf("step %d 1\n%s", t, strings.Repeat("some output of the job\n", 100)))
	if t%7 == 0 {
		s.prompt("watchdog", "Watchdog turn: program goes on.")
		s.reply("run", "tail -3 \"$BITTLE_OUTPUT\"; bittle ok")
		s.program("watchdog", "tail -3 \"$BITTLE_OUTPUT\"; bittle ok", "ok\n")
	}
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

// big writes a session of turns turns, and others sessions beside it of
// otherTurns each, interleaved. It returns the file's path.
func big(t testing.TB, turns, others, otherTurns int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "big.trak")
	g := newGen(t, path, messagingSchema)
	began := time.Now()
	var main *sess
	rest := make([]*sess, others)
	const chunk = 500 // turns in one Bulk, which holds its writes in memory
	for done := 0; done < turns; done += chunk {
		err := g.w.Bulk(func() error {
			if main == nil {
				main = g.start("main", true)
				for i := range rest {
					rest[i] = g.start(fmt.Sprintf("other %d", i+1), true)
				}
			}
			for i := done; i < min(done+chunk, turns); i++ {
				main.step()
				if otherTurns > 0 && i%max(1, turns/otherTurns) == 0 {
					for _, o := range rest {
						if o.turn < otherTurns {
							o.step()
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := g.w.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d turns and %d sessions of %d in %v", turns, others, otherTurns, time.Since(began).Round(time.Millisecond))
	return path
}
