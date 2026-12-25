//go:build unix

package host

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	trak "github.com/desx/trak/go"
)

// rootModule declares two root lists, one of objects, and a session list.
var rootModule = Module{
	Name:    "probe",
	Root:    "  things: list(str), # one per line\n  # notes: list(str), a comment\n  pairs: list(probe_pair),\n",
	Session: "  probe: list(str),\n",
	Types:   "\nobject probe_pair {\n  a: str,\n  b: num = 0,\n}\n",
}

// rootHost opens a host whose sessions are never asked anything.
func rootHost(t *testing.T, file string, mods ...Module) *Host {
	t.Helper()
	h, err := Open(Options{File: file, Modules: mods, Spec: func(*Session) (Spec, error) {
		return Spec{Model: idleModel{}, Runner: func(RunnerConfig) (Runner, error) { return noRunner{}, nil }}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// texts gives the items of a root list of strings.
func rootTexts(t *testing.T, w interface{ Latest() *trak.View }, list string) []string {
	t.Helper()
	l, err := w.Latest().List(list)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i := uint64(0); i < l.Len(); i++ {
		s, _ := w.Latest().Text(fmt.Sprintf("%s.%d", list, i))
		out = append(out, s)
	}
	return out
}

func TestRootsParsed(t *testing.T) {
	got := roots([]Module{rootModule, {Root: "x: str,\n  y : list(str)\n"}})
	want := map[string]bool{"things": true, "pairs": true, "y": true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("roots %v, want %v", got, want)
	}
}

// What Append refuses records nothing and tells nothing.
func TestAppendRefused(t *testing.T) {
	h := rootHost(t, filepath.Join(t.TempDir(), "r.trak"), rootModule)
	defer h.Close()
	ev := listen(h)
	for _, c := range []struct {
		name, list string
		items      []any
		want       string
	}{
		{"no such list", "nothing", []any{"x"}, "not a root list"},
		{"the host's own", "sessions", []any{map[string]any{}}, "not a root list"},
		{"a comment", "notes", []any{"x"}, "not a root list"},
		{"a session's list", "probe", []any{"x"}, "not a root list"},
		{"no item", "things", nil, "no item"},
		{"a bad item", "pairs", []any{map[string]any{"a": "x", "b": "not a number"}}, "pairs"},
		{"a bad item after a good one", "pairs", []any{map[string]any{"a": "ok"}, map[string]any{"b": "x"}}, "pairs"},
	} {
		t.Run(c.name, func(t *testing.T) {
			v, err := h.Append(c.list, c.items...)
			if err == nil || !strings.Contains(err.Error(), c.want) || v != 0 {
				t.Errorf("%d, %v; want an error with %q", v, err, c.want)
			}
		})
	}
	l, _ := h.File().Latest().List("pairs")
	if l.Len() != 0 || h.File().Latest().Version() != 0 {
		t.Errorf("%d pairs, version %d", l.Len(), h.File().Latest().Version())
	}
	h.call(func() {})
	if len(ev.list) != 0 {
		t.Errorf("events: %v", ev.list)
	}
}

// Appends from many goroutines: each is told, in the record's order, before
// Append returns, with its version and path; several items are one group.
func TestAppendOrderAndEvents(t *testing.T) {
	var mu sync.Mutex
	var seen []Event
	mod := rootModule
	mod.Events = func(e Event) { mu.Lock(); seen = append(seen, e); mu.Unlock() }
	h := rootHost(t, filepath.Join(t.TempDir(), "r.trak"), mod)
	defer h.Close()
	sub := listen(h)
	const workers, each = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, workers*each)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				text := fmt.Sprintf("%d.%d", w, i)
				v, err := h.Append("things", text)
				if err != nil {
					errs <- err
					return
				}
				mu.Lock()
				ok := false
				for _, e := range seen {
					ok = ok || e.Version == v && e.Kind == "root.things"
				}
				mu.Unlock()
				if !ok {
					errs <- fmt.Errorf("%s: no event before Append returned", text)
				}
				if got, _ := h.File().Latest().Text(fmt.Sprintf("things.%d", v-1)); got != text {
					errs <- fmt.Errorf("version %d holds %q, not %q", v, got, text)
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	v, err := h.Append("pairs", map[string]any{"a": "one"}, map[string]any{"a": "two", "b": 2}, map[string]any{"a": "three"})
	if err != nil || v != workers*each+3 {
		t.Fatalf("pairs: %d, %v", v, err)
	}
	waitFor(t, "every event", func() bool { sub.mu.Lock(); defer sub.mu.Unlock(); return len(sub.list) == workers*each+3 })
	sub.mu.Lock()
	defer sub.mu.Unlock()
	for i, e := range sub.list {
		kind, path := "root.things", fmt.Sprintf("things.%d", i)
		if i >= workers*each {
			kind, path = "root.pairs", fmt.Sprintf("pairs.%d", i-workers*each)
		}
		if e.Session != 0 || e.Kind != kind || e.Path != path || e.Version != uint64(i+1) || e.Text != "" {
			t.Errorf("event %d: %+v", i, e)
		}
	}
	// The three pairs were one group: the first two say another follows.
	for i, more := range []bool{true, true, false} {
		o, _ := h.File().Latest().Object(fmt.Sprintf("pairs.%d", i))
		if c, err := o.Created(); err != nil || c.More != more {
			t.Errorf("pairs.%d: %+v, %v", i, c, err)
		}
	}
}

// From a hook: Append from Check goes in the group of the hook's task, so
// its event comes after the group is written, in the record's order; from
// Events, after its group, it goes in one of its own.
func TestAppendFromHooks(t *testing.T) {
	r := newRig(t, "echo x; bittle done")
	var mu sync.Mutex
	var hookErrs []error
	var h *Host
	note := func(err error) {
		if err != nil {
			mu.Lock()
			hookErrs = append(hookErrs, err)
			mu.Unlock()
		}
	}
	mod := rootModule
	mod.Check = func(s *Session, reply string) string {
		_, err := h.Append("things", "from check")
		note(err)
		note(s.Append("probe", "beside it"))
		return ""
	}
	mod.Events = func(e Event) {
		if e.Kind == "probe" {
			_, err := h.Append("things", "from events")
			note(err)
		}
	}
	r.mods = []Module{mod}
	h = r.open()
	defer h.Close()
	ev := listen(h)
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "idle")
	waitFor(t, "the events", func() bool { return len(ev.texts("root.things")) == 2 })
	if len(hookErrs) != 0 {
		t.Fatal(hookErrs)
	}
	if got := rootTexts(t, h.File(), "things"); fmt.Sprint(got) != "[from check from events]" {
		t.Errorf("things %q", got)
	}
	// The Check's item and the session's are in one group: one time, and
	// the record's versions of both are told in order.
	at := h.File().Latest()
	l1, _ := at.Value("things.0")
	l2, _ := at.Value("sessions.0.probe.0")
	c1, _ := l1.Created()
	c2, _ := l2.Created()
	if !c1.More || c2.Version != c1.Version+1 {
		t.Errorf("not one group: %+v, %+v", c1, c2)
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	var last uint64
	order := []string{}
	for _, e := range ev.list {
		if e.Version < last {
			t.Errorf("%s: version %d after %d", e.Kind, e.Version, last)
		}
		last = e.Version
		if e.Kind == "root.things" || e.Kind == "probe" {
			order = append(order, e.Kind)
		}
	}
	if fmt.Sprint(order) != "[root.things probe root.things]" {
		t.Errorf("order %v", order)
	}
}

// After Close, Append fails and records nothing.
func TestAppendAfterClose(t *testing.T) {
	file := filepath.Join(t.TempDir(), "r.trak")
	h := rootHost(t, file, rootModule)
	if _, err := h.Append("things", "before"); err != nil {
		t.Fatal(err)
	}
	h.Close()
	if _, err := h.Append("things", "after"); !errors.Is(err, errClosed) {
		t.Errorf("after Close: %v", err)
	}
	h = rootHost(t, file, rootModule)
	defer h.Close()
	if got := rootTexts(t, h.File(), "things"); fmt.Sprint(got) != "[before]" {
		t.Errorf("things %q", got)
	}
}

// A record that takes nothing more: Append says so.
func TestAppendRecordRefuses(t *testing.T) {
	h := rootHost(t, filepath.Join(t.TempDir(), "r.trak"), rootModule)
	defer h.Close()
	h.File().Close()
	if _, err := h.Append("things", "x"); err == nil {
		t.Error("no error")
	}
}

// Crash windows: the record cut at any byte of a root append's group opens
// with the group whole or not at all, and with what came before it.
func TestAppendCrashWindows(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "r.trak")
	h := rootHost(t, file, rootModule)
	if _, err := h.Append("things", "first"); err != nil {
		t.Fatal(err)
	}
	h.call(func() {})
	before, _ := os.ReadFile(file)
	group := []any{map[string]any{"a": "one"}, map[string]any{"a": "two"}, map[string]any{"a": "three"}}
	if _, err := h.Append("pairs", group...); err != nil {
		t.Fatal(err)
	}
	h.Close()
	whole, _ := os.ReadFile(file)
	if !bytes.HasPrefix(whole, before) || len(whole) == len(before) {
		t.Fatalf("the group is not after the first item: %d, %d bytes", len(before), len(whole))
	}
	for cut := len(before); cut <= len(whole); cut++ {
		c := filepath.Join(t.TempDir(), "r.trak")
		if err := os.WriteFile(c, whole[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		h, err := Open(Options{File: c, Modules: []Module{rootModule}, Spec: func(*Session) (Spec, error) { return Spec{}, errors.New("none") }})
		if err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
		l, err := h.File().Latest().List("pairs")
		n := uint64(0)
		if err == nil {
			n = l.Len()
		}
		if want := uint64(0); cut == len(whole) && n != 3 || cut < len(whole) && n != want {
			t.Errorf("cut at %d of %d: %d pairs", cut, len(whole), n)
		}
		if got := rootTexts(t, h.File(), "things"); fmt.Sprint(got) != "[first]" {
			t.Errorf("cut at %d: things %q", cut, got)
		}
		// The host goes on writing after the cut.
		if _, err := h.Append("pairs", map[string]any{"a": "again"}); err != nil {
			t.Errorf("cut at %d: %v", cut, err)
		}
		h.Close()
	}
}

// AppendThen runs then once the group is written and before any of its
// events is told: a module's Events hook and a subscriber that read what
// then changed always see it, off the loop, from a task's hook and from an
// Events hook.
func TestAppendThenBeforeEvents(t *testing.T) {
	r := newRig(t, "echo x; bittle done")
	var mu sync.Mutex
	kept := map[string]bool{} // what then has run for, by item
	var bad []string
	var h *Host
	check := func(who string, e Event) {
		if e.Kind != "root.things" {
			return
		}
		text, _ := h.File().Latest().Text(e.Path)
		mu.Lock()
		if !kept[text] {
			bad = append(bad, who+" "+text)
		}
		mu.Unlock()
	}
	keep := func(text string) func() {
		return func() {
			if !h.onLoop() {
				t.Error("then runs off the loop")
			}
			mu.Lock()
			kept[text] = true
			mu.Unlock()
		}
	}
	var hookErrs []error
	note := func(err error) {
		if err != nil {
			mu.Lock()
			hookErrs = append(hookErrs, err)
			mu.Unlock()
		}
	}
	mod := rootModule
	mod.Check = func(s *Session, reply string) string {
		_, err := h.AppendThen("things", keep("from check"), "from check")
		note(err)
		mu.Lock()
		if kept["from check"] {
			bad = append(bad, "then ran before the hook's group was written")
		}
		mu.Unlock()
		return ""
	}
	mod.Events = func(e Event) {
		check("module", e)
		if e.Kind == "root.things" && strings.HasPrefix(e.Path, "things.") {
			if text, _ := h.File().Latest().Text(e.Path); text == "from check" {
				_, err := h.AppendThen("things", keep("from events"), "from events")
				note(err)
			}
		}
	}
	r.mods = []Module{mod}
	h = r.open()
	defer h.Close()
	var seen sync.WaitGroup
	const n = 300
	seen.Add(n + 2)
	h.Subscribe(func(e Event) {
		if e.Kind == "root.things" {
			check("subscriber", e)
			seen.Done()
		}
	})
	for i := range n {
		text := fmt.Sprint("off ", i)
		if _, err := h.AppendThen("things", keep(text), text); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		if !kept[text] {
			t.Errorf("%s: then has not run when AppendThen returns", text)
		}
		mu.Unlock()
	}
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "idle")
	seen.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(bad) != 0 || len(hookErrs) != 0 {
		t.Errorf("read before then: %q; hooks: %v", bad, hookErrs)
	}
	if !kept["from check"] || !kept["from events"] {
		t.Errorf("then not run from the hooks: %v", kept)
	}
}

// A group that is not written: then does not run, nothing is told or
// recorded, and Append's caller hears of it.
func TestAppendNotWritten(t *testing.T) {
	h := rootHost(t, filepath.Join(t.TempDir(), "r.trak"), rootModule)
	defer h.Close()
	ev := listen(h)
	ran := false
	_, err := h.appendWait("things", func() (uint64, error) {
		v, err := h.appendRoot("things", []any{"lost"}, func() { ran = true })
		h.gerr = errors.New("another part of the group failed")
		return v, err
	})
	if err == nil || !strings.Contains(err.Error(), "could not be written") {
		t.Errorf("err %v", err)
	}
	if _, err := h.Append("things", "kept"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the second event", func() bool { return len(ev.texts("root.things")) == 1 })
	if ran {
		t.Error("then ran")
	}
	if got := rootTexts(t, h.File(), "things"); fmt.Sprint(got) != "[kept]" {
		t.Errorf("things %q", got)
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	for _, e := range ev.list {
		if e.Kind == "root.things" && e.Path != "things.0" {
			t.Errorf("told %+v", e)
		}
	}
}
