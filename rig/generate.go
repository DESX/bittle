package rig

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"time"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle"
)

// GenerateOptions say what Generate writes.
type GenerateOptions struct {
	Out      string
	Sessions int
	Turns    int     // in each session
	Full     float64 // the share of turns with a reply, launch, output and states
	Seed     uint64
	App      string
	Folder   string
	Prefix   string
}

// Generate writes a trak file directly, without the loop: the same lists and
// fields that real sessions have, for testing at size.
func Generate(o GenerateOptions, out io.Writer) error {
	if o.Sessions < 1 || o.Turns < 1 {
		return errors.New("sessions and turns must be above 0")
	}
	if _, err := os.Stat(o.Out); err == nil {
		return fmt.Errorf("%s exists already", o.Out)
	}
	w, err := trak.OpenWriter(o.Out, bittle.Schema(), nil)
	if err != nil {
		return err
	}
	began := time.Now()
	g := &generator{GenerateOptions: o, w: w, rnd: rand.New(rand.NewPCG(o.Seed, 7))}
	// No turn takes more than 40 seconds, so the last one is in the past.
	g.now = time.Now().Add(-time.Duration(o.Sessions*o.Turns+o.Sessions+1) * 40 * time.Second)
	err = w.Bulk(g.all)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(o.Out)
		return err
	}
	size := int64(0)
	if st, err := os.Stat(o.Out); err == nil {
		size = st.Size()
	}
	fmt.Fprintf(out, "%s: %d sessions, %d turns, %d events, %d bytes in %s\n", o.Out, o.Sessions, o.Sessions*o.Turns, g.events, size, time.Since(began).Round(time.Millisecond))
	return nil
}

type generator struct {
	GenerateOptions
	w      *trak.Writer
	rnd    *rand.Rand
	now    time.Time
	events int
	err    error // the first one; nothing is written after it
}

func (g *generator) add(list string, v any) string {
	if g.err != nil {
		return ""
	}
	a, err := g.w.AppendAt(list, v, g.now)
	g.err = err
	g.events++
	return a.Path
}

func (g *generator) pass(max time.Duration) {
	g.now = g.now.Add(time.Duration(g.rnd.Int64N(int64(max))) + time.Millisecond)
}

// together is how many sessions are under way at the same time, so that their
// turns interleave in the file as they do in life.
const together = 5

func (g *generator) all() error {
	g.add("opened", map[string]any{"app": g.App, "version": "generated"})
	g.add("backends", map[string]any{"name": "fake", "kind": "fake", "options": "", "state": "connected"})
	for s := 0; s < g.Sessions && g.err == nil; s += together {
		n := min(together, g.Sessions-s)
		var open [together]genSession
		for i := range n {
			open[i] = g.session(s + i)
		}
		for t := 0; t < g.Turns && g.err == nil; t++ {
			for i := range n {
				g.turn(&open[i], t)
			}
		}
		for i := range n {
			if g.err == nil && (s+i)%25 == 24 { // something to find in the past
				_, g.err = g.w.Remove(open[i].path)
				g.events++
			}
		}
	}
	return g.err
}

type genSession struct {
	path, folder, mark string
	inbox              int
}

var (
	genWords   = strings.Fields("build parser index cache socket ledger matrix engine window buffer schema query branch widget kernel packet signal thread module canvas")
	genVerbs   = strings.Fields("fix check rewrite measure test trace split merge rename document simplify port profile review")
	genFolders = []string{"", "work", "work/engine", "work/ui", "home", "home/garden", "experiments", "experiments/2026/autumn"}
)

func (g *generator) pick(words []string) string { return words[g.rnd.IntN(len(words))] }

func (g *generator) phrase() string {
	return g.pick(genVerbs) + " the " + g.pick(genWords) + " " + g.pick(genWords)
}

func (g *generator) session(n int) genSession {
	g.pass(2 * time.Second)
	id := strconv.FormatUint(g.rnd.Uint64(), 36)
	s := genSession{folder: g.Folder + "/gen-" + strconv.Itoa(n), mark: id[:min(8, len(id))]}
	s.path = g.add("sessions", map[string]any{"depth": 0, "folder": s.folder, "mark": s.mark})
	g.add(s.path+".name", fmt.Sprintf("%s (%d)", g.phrase(), n))
	if f := g.pick(genFolders); f != "" {
		g.add(s.path+".path", f)
	}
	g.add(s.path+".state", map[string]any{"state": "idle"})
	return s
}

func (g *generator) state(s *genSession, state string, turn int) {
	g.add(s.path+".state", map[string]any{"state": state, "turn": turn})
}

// turn writes one turn. Every tenth begins with a message of the user, and the
// one before it ends the run.
func (g *generator) turn(s *genSession, t int) {
	ask := t%10 == 0
	end := t%10 == 9 || t == g.Turns-1
	full := g.Full >= 1 || g.rnd.Float64() < g.Full
	v := map[string]any{"kind": "auto", "by": "harness"}
	prompt := "[automated] Your script ended with exit code 0 after 0.4 s. It printed nothing."
	if ask {
		text := fmt.Sprintf("Please %s, then %s.", g.phrase(), g.phrase())
		g.add(s.path+".inbox", map[string]any{"from": "user", "text": text})
		s.inbox++
		v["kind"], v["by"], v["message"] = "user", "user", text
		prompt = "[user " + s.mark + "]\n" + text
	}
	v["inbox"], v["prompt"] = s.inbox, prompt
	if full {
		g.state(s, "waiting", t)
	}
	path := g.add(s.path+".turns", v)
	if !full {
		g.pass(2 * time.Second)
		return
	}
	g.pass(3 * time.Second)
	g.state(s, "generating", t)
	latency := g.rnd.IntN(9000) + 500
	g.now = g.now.Add(time.Duration(latency) * time.Millisecond)
	summary := g.phrase()
	script := fmt.Sprintf("%s start 1 %q\ngrep -rn %s src | head -%d\n", g.Prefix, summary, g.pick(genWords), g.rnd.IntN(40)+1)
	if end {
		script += g.Prefix + " done 'Finished.'\n"
	}
	g.add(path+".reply", map[string]any{"text": script, "latency": latency, "retries": 0, "used": (t%150 + 1) * 1000, "limit": 200000, "check": "ok", "level": 1, "summary": summary})
	file := fmt.Sprintf("%s/out/%s-%d.txt", s.folder, g.now.Format("150405"), t)
	g.add(path+".launch", map[string]any{"approval": "auto", "file": file})
	g.state(s, "bash", t)
	var b strings.Builder
	for i := range g.rnd.IntN(12) {
		fmt.Fprintf(&b, "src/%s.go:%d: %s\n", g.pick(genWords), i*17+3, g.phrase())
	}
	took := g.rnd.IntN(8000) + 5
	g.now = g.now.Add(time.Duration(took) * time.Millisecond)
	if end {
		g.add(path+".chat", "I had a look: "+g.phrase()+".")
		g.add(path+".result", map[string]any{"kind": "done", "text": "Finished."})
	}
	g.add(path+".exit", map[string]any{"reason": "ended", "code": 0, "duration": took, "bytes": b.Len(), "output": b.String()})
	if end {
		g.add(s.path+".state", map[string]any{"state": "idle", "detail": "done: Finished.", "turn": t})
	}
}
