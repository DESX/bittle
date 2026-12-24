// Package history shows a session's whole record as plain text, before
// compactions too: to the agent as `bittle history KIND`, and to the person
// as HTTP pages. It reads the host's trak file and nothing else.
// docs/ARCHITECTURE.md, section 4 (b), is its contract.
package history

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

// Prompt is the module's part of the system prompt. {P} is the prefix.
const Prompt = `{P} history KIND prints what was said and run in this session, also what your notes replaced. One line per item: TURN TIME KIND text, newlines shown as ⏎. KIND is user, agent, scripts, outputs, watchdog, compactions or all. Flags: --last N (turns), --range A:B, --grep TEXT, --full (whole texts). Use {P} history user to recheck the user's own words, above all after your context was replaced by notes.`

// Options set up the module.
type Options struct {
	File func() *trak.File // the host's file, such as func() *trak.File { return h.File().File }
	// Others lets --session read any session of the file. Off, a program
	// reads only its own session's history.
	Others bool
	// Waiters is how many requests to Handler may wait for the record at
	// once (after= with wait=); 0: 64.
	Waiters int
}

// Module is history as a host module: the command and its prompt.
func Module(o Options) host.Module {
	return host.Module{Name: "history", Prompt: Prompt,
		Commands: map[string]func(host.Call) int{"history": func(c host.Call) int { return command(o, c) }}}
}

// query is what `history` is asked for.
type query struct {
	Kind     string // user, agent, scripts, outputs, watchdog, compactions or all
	From, To int    // turns, both included; 0: from the first, to the last
	Last     int    // the last N turns, instead of From and To
	Grep     string // only items whose text holds this, in any case
	Full     bool   // whole texts, each after a line "=== TURN TIME KIND"
}

const usage = `usage: history KIND [--last N | --range A:B] [--grep TEXT] [--full] [--session N]
KIND: user, agent, scripts, outputs, watchdog, compactions, all`

func command(o Options, c host.Call) int { return run(o, c.Session.Number(), c.Args, c.Out) }

// run is the command, called from session own.
func run(o Options, own int, args []string, out io.Writer) int {
	q, n, err := parse(args)
	if err != nil {
		fmt.Fprintf(out, "history: %v\n%s\n", err, usage)
		return 2
	}
	if n == 0 {
		n = own
	}
	if n != own && !o.Others {
		fmt.Fprintln(out, "history: this program may read only its own session's history")
		return 1
	}
	w := bufio.NewWriterSize(out, 16<<10)
	found, err := write(o.File(), n, q, w)
	if ferr := w.Flush(); err == nil {
		err = ferr
	}
	switch {
	case err != nil:
		fmt.Fprintf(out, "history: %v\n", err)
		return 1
	case found == 0:
		return 1 // as grep: nothing matched
	}
	return 0
}

var kinds = []string{"user", "agent", "scripts", "outputs", "watchdog", "compactions", "all"}

// parse reads KIND and the flags.
func parse(args []string) (q query, session int, err error) {
	if len(args) == 0 {
		return q, 0, errors.New("which kind?")
	}
	q.Kind = args[0]
	known := false
	for _, k := range kinds {
		known = known || k == q.Kind
	}
	if !known {
		return q, 0, fmt.Errorf("unknown kind %q", q.Kind)
	}
	number := func(s string) (int, error) {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("%q is not a number of turns", s)
		}
		return n, nil
	}
	for i := 1; i < len(args); i++ {
		flag, value := args[i], ""
		if f, v, ok := strings.Cut(flag, "="); ok {
			flag, value = f, v
		} else if flag != "--full" && i+1 < len(args) {
			i++
			value = args[i]
		}
		switch flag {
		case "--full":
			q.Full = true
		case "--last":
			q.Last, err = number(value)
		case "--range":
			a, b, ok := strings.Cut(value, ":")
			if !ok {
				return q, 0, fmt.Errorf("--range wants A:B, such as 3:10, 3: or :10")
			}
			if a != "" {
				q.From, err = number(a)
			}
			if b != "" && err == nil {
				q.To, err = number(b)
			}
		case "--grep":
			if value == "" {
				return q, 0, errors.New("--grep wants a text")
			}
			q.Grep = value
		case "--session":
			session, err = number(value)
		default:
			return q, 0, fmt.Errorf("unknown flag %q", flag)
		}
		if err != nil {
			return q, 0, err
		}
	}
	return q, session, nil
}

// views: the lists each kind reads.
func views(kind string, s *session) []string {
	agent := "replies"
	if s.lists["messages"] != nil {
		agent = "messages"
	}
	switch kind {
	case "user":
		return []string{"inbox"}
	case "agent":
		return []string{agent}
	case "compactions":
		return []string{"replies"}
	case "all":
		if agent == "messages" {
			return []string{"inbox", "messages", "replies", "programs"}
		}
		return []string{"inbox", "replies", "programs"}
	}
	return []string{"programs"} // scripts, outputs, watchdog
}

// line is one item as the command shows it.
type line struct {
	turn int
	time time.Time
	kind string
	text string
}

// lines are what an item shows in a view; most show one line or none.
func lines(view string, it item, messages bool) []line {
	want := func(k string) bool { return view == "all" || view == k }
	one := func(kind, text string) []line { return []line{{it.Turn, it.Time, kind, text}} }
	switch it.List {
	case "inbox":
		if it.Source == "user" && want("user") {
			return one("user", it.Text)
		}
		if it.Source != "user" && view == "all" {
			return one("post", it.Source+": "+it.Text)
		}
	case "messages":
		if want("agent") {
			return one("agent", it.Text)
		}
	case "replies":
		// Without messaging the agent's messages are its replies. In all,
		// a reply that ran shows as its script, so only the others show.
		switch {
		case it.Use == "notes":
			if want("compactions") {
				return one("compaction", it.Text)
			}
		case messages || it.Use == "failed":
		case view == "agent", view == "all" && it.Use != "run":
			return one("agent", it.Text)
		}
	case "programs":
		var out []line
		kind := map[string]string{"job": "scripts", "watchdog": "watchdog"}[it.Kind]
		if kind == "" {
			return nil // the host's own look at a job
		}
		if want(kind) {
			out = one(strings.TrimSuffix(kind, "s"), fmt.Sprintf("#%d %s", it.Program, it.Text))
		}
		if want("outputs") {
			l := line{it.Turn, it.Time, "output", output(it)}
			if it.End != nil {
				l.time = it.End.Created.Time
			}
			out = append(out, l)
		}
		return out
	}
	return nil
}

// output is what the record keeps of a program's output: its head and tail,
// and the file that holds all of it.
func output(it item) string {
	e := it.End
	if e == nil {
		return fmt.Sprintf("#%d has not ended; its output is in %s", it.Program, it.File)
	}
	if e.Bytes == 0 {
		return fmt.Sprintf("#%d %s, no output", it.Program, e.How)
	}
	text := e.Head + e.Tail
	switch head, tail := int64(len(e.Head)), int64(len(e.Tail)); {
	case e.Bytes <= head || tail == 0:
		text = e.Head
	case e.Bytes <= head+tail: // they overlap
		text = e.Head + e.Tail[head+tail-e.Bytes:]
	case head > 0:
		text = fmt.Sprintf("%s\n[... %d bytes left out ...]\n%s", e.Head, e.Bytes-head-tail, e.Tail)
	}
	return fmt.Sprintf("#%d %s, %d bytes, all in %s:\n%s", it.Program, e.How, e.Bytes, it.File, text)
}

// width is how much of a text one line shows; --full shows all of it.
const width = 1000

// oneLine makes a text one line: each newline shows as ⏎.
func oneLine(text string) string {
	text = strings.NewReplacer("\r\n", "⏎", "\n", "⏎", "\r", "⏎").Replace(strings.TrimRight(text, "\r\n"))
	if len(text) <= width {
		return text
	}
	cut := width
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return fmt.Sprintf("%s… (%d bytes more: --full shows all)", text[:cut], len(text)-cut)
}

// timeFormat is how a line shows its time: UTC, to the second.
const timeFormat = "2006-01-02T15:04:05Z"

// write writes session n's items of one kind to w as the command prints
// them, as it reads them, and says how many it wrote.
func write(f *trak.File, n int, q query, w io.Writer) (found int, err error) {
	s, err := open(f, n)
	if err != nil {
		return 0, err
	}
	a, b := max(q.From, 1), q.To
	if b == 0 {
		b = math.MaxInt - 1 // and the messages no prompt has told yet
	}
	if q.Last > 0 {
		a, b = max(s.turns()-q.Last+1, 1), math.MaxInt-1
	}
	s.ends = q.Kind == "outputs" || q.Kind == "all"
	t := &turner{s: s}
	var cs []*cursor
	for _, list := range views(q.Kind, s) {
		lo, hi, err := s.bounds(list, a, b)
		if err != nil {
			return 0, err
		}
		cs = append(cs, &cursor{s: s, t: t, list: list, row: lo, hi: hi})
	}
	grep := strings.ToLower(q.Grep)
	messages := s.lists["messages"] != nil
	err = merge(cs, func(it item) (bool, error) {
		for _, l := range lines(q.Kind, it, messages) {
			if grep != "" && !strings.Contains(strings.ToLower(l.text), grep) {
				continue
			}
			found++
			head := fmt.Sprintf("%d %s %s", l.turn, l.time.UTC().Format(timeFormat), l.kind)
			if q.Full {
				_, err = fmt.Fprintf(w, "=== %s\n%s\n", head, strings.TrimRight(l.text, "\n"))
			} else {
				_, err = fmt.Fprintf(w, "%s %s\n", head, oneLine(l.text))
			}
			if err != nil {
				return false, err
			}
		}
		return true, nil
	})
	return found, err
}
