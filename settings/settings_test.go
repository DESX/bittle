package settings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
)

// rig is a host with settings, a fake model named "fake" and programs on
// this machine.
type rig struct {
	t     *testing.T
	file  string
	dir   string
	fake  *backend.Fake
	gone  atomic.Bool // Model refuses "spare"
	specs atomic.Int64
	runs  []RunContext
	mu    sync.Mutex
	s     *Settings
	h     *host.Host
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, dir: t.TempDir()}
	r.file = filepath.Join(r.dir, "s.trak")
	r.fake = backend.NewFake()
	r.fake.More = func(host.Request) backend.Step { return backend.Step{Text: "bittle done"} }
	t.Cleanup(r.fake.Close)
	r.open()
	return r
}

func (r *rig) options() Options {
	return Options{
		Settings: append(BuiltIn(), Setting{Name: "tone", Kind: Enum, Choices: []string{"calm", "brisk"}, Default: "calm"}),
		Model: func(name string) (host.Model, error) {
			r.specs.Add(1)
			if name == "fake" || name == "spare" && !r.gone.Load() {
				return r.fake, nil
			}
			return nil, fmt.Errorf("no connection %q", name)
		},
		Runner: func(c RunContext) func(host.RunnerConfig) (host.Runner, error) {
			r.mu.Lock()
			r.runs = append(r.runs, c)
			r.mu.Unlock()
			c.Workdir = r.dir
			return Shell(c)
		},
	}
}

func (r *rig) open() {
	o := r.options()
	o.Settings[0].Default = "fake"
	s, h, err := Open(o, host.Options{File: r.file})
	if err != nil {
		r.t.Fatal(err)
	}
	r.s, r.h = s, h
	r.t.Cleanup(func() { h.Close() })
}

func (r *rig) reopen() {
	r.h.Close()
	r.open()
}

func (r *rig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

// until waits for ok, at most 10 s.
func (r *rig) until(what string, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("waited for %s", what)
		}
	}
}

// ask sends a message and returns the MaxTokens of the request it causes.
func (r *rig) ask(s *host.Session) int {
	r.t.Helper()
	before := len(r.fake.Asked())
	r.until("idle", func() bool { return s.State() == "idle" })
	s.Send("user", "hello")
	r.until("a request", func() bool { return len(r.fake.Asked()) > before })
	r.until("idle again", func() bool { return s.State() == "idle" })
	return r.fake.Asked()[before].MaxTokens
}

func TestCheck(t *testing.T) {
	r := newRig(t)
	for _, c := range []struct{ name, in, out, err string }{
		{"workdir", " /tmp/x ", "/tmp/x", ""},
		{"workdir", "a\nb", "", "one line"},
		{"workdir", strings.Repeat("x", 4097), "", "one line"},
		{"model", "spare", "spare", ""},
		{"model", "nobody", "", `no connection "nobody"`},
		{"shown", "12000", "12000", ""},
		{"shown", "1.5e4", "15000", ""},
		{"shown", "99", "", "below the least, 100"},
		{"shown", "20000000", "", "above the most, 10000000"},
		{"shown", "12.5", "", "not a whole number"},
		{"shown", "lots", "", "not a number"},
		{"shown", "NaN", "", "not a number"},
		{"compact_at", "-1", "-1", ""},
		{"compact_at", "-2", "", "below the least"},
		{"silence", "90s", "1m30s", ""},
		{"silence", "1h", "1h0m0s", ""},
		{"silence", "90", "", "not a duration"},
		{"silence", "1s", "", "below the least, 5s"},
		{"silence", "2h", "", "above the most, 1h0m0s"},
		{"tone", "brisk", "brisk", ""},
		{"tone", "loud", "", "not one of calm, brisk"},
		{"run_context", "", "local", ""},
		{"run_context", "local", "local", ""},
		{"run_context", "ssh:me@box:2222>docker:dev > wsl:Ubuntu", "ssh:me@box:2222 > docker:dev > wsl:Ubuntu", ""},
		{"run_context", "ssh:-oProxyCommand=x", "", "needs a name"},
		{"run_context", "ftp:box", "", "is not local"},
	} {
		got, err := r.s.valid(r.s.byName[c.name], c.in)
		if c.err == "" && (err != nil || got != c.out) || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s %q: %q, %v; want %q, %q", c.name, c.in, got, err, c.out, c.err)
		}
	}
	b := &Setting{Name: "b", Kind: Bool}
	for in, out := range map[string]string{"true": "true", "0": "false", "T": "true", "yes": ""} {
		if got, err := r.s.check(b, in); got != out || (err != nil) != (out == "") {
			t.Errorf("bool %q: %q %v", in, got, err)
		}
	}
	// Refused at set time, and nothing changes.
	for _, c := range []struct{ scope, name, value, err string }{
		{"defaults", "shown", "1", "below"},
		{"global", "shown", "200", "set in defaults or a session"},
		{"defaults", "bash", "/bin/bash", "is global"},
		{"session", "shown", "200", "no session 7"},
		{"nowhere", "shown", "200", "not global, defaults or session"},
		{"defaults", "nothing", "1", `no setting "nothing"`},
	} {
		if err := r.s.Set(c.scope, 7, c.name, c.value); err == nil || !strings.Contains(err.Error(), c.err) {
			t.Errorf("Set %s %s %s: %v", c.scope, c.name, c.value, err)
		}
	}
	if v := r.s.Values(0)["shown"]; v != "8000" {
		t.Errorf("shown is %q after refusals", v)
	}
}

func TestOpenRefuses(t *testing.T) {
	model := func(string) (host.Model, error) { return backend.NewFake(), nil }
	file := filepath.Join(t.TempDir(), "s.trak")
	for what, defs := range map[string][]Setting{
		"a bad default":              {{Name: "n", Kind: Number, Default: "x"}},
		"twice":                      {{Name: "n", Kind: Bool, Default: "true"}, {Name: "n", Kind: Bool, Default: "true"}},
		"a bad name":                 {{Name: "a.b", Kind: Bool, Default: "true"}},
		"a built-in of another kind": {{Name: "shown", Kind: String}},
	} {
		if _, _, err := Open(Options{Settings: defs, Model: model}, host.Options{File: file}); err == nil {
			t.Errorf("%s: opened", what)
		}
	}
	if _, _, err := Open(Options{Model: model}, host.Options{File: file, Spec: func(*host.Session) (host.Spec, error) { return host.Spec{}, nil }}); err == nil {
		t.Error("opened with a Spec of its own")
	}
}

// A session's own value wins over the defaults, which win over the declared
// default; all of it survives a reopen, resets too.
func TestScopesAndReopen(t *testing.T) {
	r := newRig(t)
	a, err := r.h.Start("a")
	r.must(err)
	b, err := r.h.Start("b")
	r.must(err)
	r.must(r.s.Set("defaults", 0, "shown", "9000"))
	r.must(r.s.Set("defaults", 0, "silence", "3m"))
	r.must(r.s.Set("session", a.Number(), "shown", "10000"))
	r.must(r.s.Set("session", b.Number(), "silence", "4m"))
	r.must(r.s.Reset("session", b.Number(), "silence"))
	r.must(r.s.Set("global", 0, "bash", "/bin/bash"))
	r.must(r.s.Set("defaults", 0, "tone", "brisk"))
	r.must(r.s.Reset("defaults", 0, "tone"))
	want := map[int]map[string]string{
		0:          {"shown": "9000", "silence": "3m0s", "fails": "5", "bash": "/bin/bash", "tone": "calm", "model": "fake"},
		a.Number(): {"shown": "10000", "silence": "3m0s", "fails": "5", "bash": "/bin/bash"},
		b.Number(): {"shown": "9000", "silence": "3m0s"},
	}
	for round := range 2 {
		for n, w := range want {
			v := r.s.Values(n)
			for k, x := range w {
				if v[k] != x {
					t.Errorf("round %d, session %d: %s is %q, want %q", round, n, k, v[k], x)
				}
			}
		}
		r.reopen()
	}
	p, err := r.s.Page("session", a.Number())
	r.must(err)
	for _, it := range p.Settings {
		if it.Name == "shown" && (!it.Own || it.Value != "10000" || it.Base != "9000") || it.Name == "fails" && it.Own || it.Global {
			t.Errorf("page item %+v", it)
		}
	}
}

// A change reaches a session before its next prompt: its own, or a default
// it inherits; a default it overrides does not.
func TestReconfigure(t *testing.T) {
	r := newRig(t)
	a, err := r.h.Start("a")
	r.must(err)
	b, err := r.h.Start("b")
	r.must(err)
	r.must(r.s.Set("session", b.Number(), "max_tokens", "50"))
	if got := r.ask(a); got != 0 {
		t.Errorf("a asked with %d", got)
	}
	r.must(r.s.Set("defaults", 0, "max_tokens", "300"))
	if got := r.ask(a); got != 300 {
		t.Errorf("a, after the defaults changed: %d", got)
	}
	if got := r.ask(b); got != 50 {
		t.Errorf("b keeps its own: %d", got)
	}
	r.must(r.s.Set("session", a.Number(), "max_tokens", "700"))
	if got := r.ask(a); got != 700 {
		t.Errorf("a, after its own changed: %d", got)
	}
	r.must(r.s.Reset("session", b.Number(), "max_tokens"))
	if got := r.ask(b); got != 300 {
		t.Errorf("b, reset: %d", got)
	}
	// The run context reaches the runner.
	r.must(r.s.Set("session", a.Number(), "workdir", "/somewhere"))
	r.ask(a)
	r.mu.Lock()
	last := r.runs[len(r.runs)-1]
	r.mu.Unlock()
	if last.Session != a.Number() || last.Workdir != "/somewhere" || len(last.Hops) != 0 {
		t.Errorf("the last run context %+v", last)
	}
}

// Start gives the new session its own values from its first Spec on, and
// keeps only those that differ from the defaults.
func TestStart(t *testing.T) {
	r := newRig(t)
	r.must(r.s.Set("defaults", 0, "shown", "9000"))
	s, err := r.s.Start("new", map[string]string{"run_context": "ssh:me@box:2222", "shown": "9000", "max_tokens": "120"})
	r.must(err)
	r.mu.Lock()
	first := r.runs[len(r.runs)-1]
	r.mu.Unlock()
	if first.Session != s.Number() || shell.LocalSSH(first.Hops) != 1 || first.Hops[0].Port != "2222" {
		t.Errorf("its first run context %+v", first)
	}
	r.reopen()
	r.s.mu.Lock()
	own := r.s.own[s.Number()]
	r.s.mu.Unlock()
	if len(own) != 2 || own["run_context"] != "ssh:me@box:2222" || own["max_tokens"] != "120" {
		t.Errorf("its own after a reopen: %v", own)
	}
	for _, v := range []map[string]string{{"shown": "1"}, {"bash": "x"}, {"nothing": "1"}} {
		if _, err := r.s.Start("bad", v); err == nil {
			t.Errorf("started with %v", v)
		}
	}
	if n := len(r.h.Sessions()); n != 1 {
		t.Errorf("%d sessions", n)
	}
}

// Spec reads memory only: it writes nothing and is quick.
func TestSpecQuick(t *testing.T) {
	r := newRig(t)
	s, err := r.h.Start("a")
	r.must(err)
	r.must(r.s.Set("session", s.Number(), "run_context", "ssh:me@box > docker:dev"))
	version := r.h.File().Version()
	const n = 20000
	began := time.Now()
	for range n {
		if _, err := r.s.Spec(s); err != nil {
			t.Fatal(err)
		}
	}
	each := time.Since(began) / n
	if v := r.h.File().Version(); v != version {
		t.Errorf("Spec wrote: version %d, then %d", version, v)
	}
	if each > 200*time.Microsecond {
		t.Errorf("Spec takes %v", each)
	}
	t.Logf("Spec takes %v", each)
}

// A Spec that fails at load leaves the session broken; a fix brings it back.
func TestBrokenThenFixed(t *testing.T) {
	r := newRig(t)
	s, err := r.h.Start("a")
	r.must(err)
	n := s.Number()
	r.must(r.s.Set("session", n, "model", "spare"))
	r.gone.Store(true) // its connection went away
	r.reopen()
	s = r.h.Session(n)
	r.until("broken", func() bool { return s.State() == "broken" })
	if err := s.Err(); err == nil || !strings.Contains(err.Error(), `model "spare"`) {
		t.Errorf("why: %v", err)
	}
	if err := r.s.Set("session", n, "model", "spare"); err == nil {
		t.Error("set to a model that is gone")
	}
	r.must(r.s.Set("session", n, "model", "fake"))
	r.until("idle", func() bool { return s.State() == "idle" })
	r.ask(s)
}

func TestHTTP(t *testing.T) {
	r := newRig(t)
	srv := httptest.NewServer(r.s.Handler())
	defer srv.Close()
	call := func(method, path, body string, bittle bool) (int, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if bittle {
			req.Header.Set("X-Bittle", "1")
		}
		res, err := http.DefaultClient.Do(req)
		r.must(err)
		defer res.Body.Close()
		var out map[string]any
		json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	for _, c := range []struct {
		method, path, body string
		bittle             bool
		code               int
		err                string
	}{
		{"POST", "/set", `{"scope":"defaults","name":"shown","value":"9000"}`, false, 403, "X-Bittle"},
		{"POST", "/start", `{"name":"x"}`, false, 403, "X-Bittle"},
		{"POST", "/set", `not json`, true, 400, "JSON object"},
		{"POST", "/set", `{"scope":"defaults","name":"shown","value":"1"}`, true, 400, "below the least"},
		{"POST", "/set", `{"scope":"defaults","name":"shown","value":"9000"}`, true, 200, ""},
		{"POST", "/reset", `{"scope":"defaults","name":"silence"}`, true, 200, ""},
		{"POST", "/start", `{"name":"x","values":{"run_context":"ssh:"}}`, true, 400, "needs a name"},
		{"POST", "/start", `{"name":"x","values":{"max_tokens":"10"}}`, true, 201, ""},
		{"POST", "/set", `{"scope":"session","session":1,"name":"max_tokens","value":"20"}`, true, 200, ""},
		{"GET", "/values?scope=session&session=1", "", false, 200, ""},
		{"GET", "/values?scope=session&session=9", "", false, 400, "no session 9"},
		{"GET", "/values?scope=other", "", false, 400, "not global"},
	} {
		code, out := call(c.method, c.path, c.body, c.bittle)
		e, _ := out["error"].(string)
		if code != c.code || !strings.Contains(e, c.err) || c.err == "" && e != "" {
			t.Errorf("%s %s %s: %d %v", c.method, c.path, c.body, code, out)
		}
	}
	_, out := call("GET", "/values?scope=session&session=1", "", false)
	b, _ := json.Marshal(out["settings"])
	var items []Item
	json.Unmarshal(b, &items)
	got := map[string]Item{}
	for _, it := range items {
		got[it.Name] = it
	}
	if it := got["max_tokens"]; !it.Own || it.Value != "20" || it.Base != "0" || got["shown"].Value != "9000" || got["shown"].Own {
		t.Errorf("the session's page: %+v %+v", it, got["shown"])
	}
	if _, ok := got["bash"]; ok {
		t.Error("a global setting on a session's page")
	}
}

// Changes, Specs, starts and pages at once, for the race detector.
func TestRace(t *testing.T) {
	r := newRig(t)
	s, err := r.h.Start("a")
	r.must(err)
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 20 {
				var err error
				switch i {
				case 0:
					err = r.s.Set("defaults", 0, "shown", fmt.Sprint(1000+j))
				case 1:
					err = r.s.Set("session", s.Number(), "max_tokens", fmt.Sprint(j))
				case 2:
					_, err = r.s.Start(fmt.Sprint("s", j), map[string]string{"max_tokens": fmt.Sprint(j + 1)})
				case 3:
					_, err = r.s.Page("defaults", 0)
					r.s.Values(s.Number())
				}
				if err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for _, x := range r.h.Sessions()[1:] {
		want := x.Number() - 1 // started in order: s0 is session 2 with max_tokens 1
		if got := r.s.Values(x.Number())["max_tokens"]; got != fmt.Sprint(want) {
			t.Errorf("session %d: max_tokens %s, want %d", x.Number(), got, want)
		}
	}
	if r.s.Values(0)["shown"] != "1019" {
		t.Errorf("shown %s", r.s.Values(0)["shown"])
	}
}

// Each change is told as a host event, root.settings, once it is recorded;
// a Start's own values are one group, told together.
func TestEvents(t *testing.T) {
	r := newRig(t)
	var mu sync.Mutex
	var paths []string
	r.h.Subscribe(func(e host.Event) {
		if e.Kind == "root.settings" && e.Session == 0 {
			mu.Lock()
			paths = append(paths, e.Path)
			mu.Unlock()
		}
	})
	told := func() int { mu.Lock(); defer mu.Unlock(); return len(paths) }
	for _, c := range []struct {
		name string
		do   func() error
		want int
	}{
		{"set a default", func() error { return r.s.Set("defaults", 0, "shown", "9000") }, 1},
		{"a refused value", func() error {
			if r.s.Set("defaults", 0, "shown", "1") == nil {
				return fmt.Errorf("taken")
			}
			return nil
		}, 1},
		{"set a global value", func() error { return r.s.Set("global", 0, "bash", "/bin/bash") }, 2},
		{"reset", func() error { return r.s.Reset("defaults", 0, "shown") }, 3},
		{"start with three own values", func() error {
			_, err := r.s.Start("x", map[string]string{"shown": "7000", "max_tokens": "5", "tone": "brisk"})
			return err
		}, 6},
		{"start with none", func() error { _, err := r.s.Start("y", nil); return err }, 6},
	} {
		r.must(c.do())
		r.until(fmt.Sprintf("%s: %d events", c.name, c.want), func() bool { return told() == c.want })
	}
	// The start's items are in the group of the session's start, so none
	// ends a group.
	for i := range 3 {
		o, err := r.h.File().Latest().Object(fmt.Sprintf("settings.%d", 3+i))
		r.must(err)
		if a, err := o.Created(); err != nil || !a.More {
			t.Errorf("the start's item %d: %+v, %v", i, a, err)
		}
	}
}

// A subscriber that reads the values on each root.settings event sees the
// change: memory changes before the event is told.
func TestEventSeesMemory(t *testing.T) {
	r := newRig(t)
	read := make(chan string, 1)
	r.h.Subscribe(func(e host.Event) {
		if e.Kind == "root.settings" {
			read <- r.s.Values(0)["shown"]
		}
	})
	for i := range 300 {
		want := fmt.Sprint(1000 + i)
		r.must(r.s.Set("defaults", 0, "shown", want))
		select {
		case got := <-read:
			if got != want {
				t.Fatalf("set %d: read %s", i, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("set %d: no event", i)
		}
	}
}

// Crash windows: the record cut anywhere in a Start opens with the
// session and its own values, run_context among them, or with neither.
func TestStartOneGroup(t *testing.T) {
	r := newRig(t)
	r.h.Close()
	before, err := os.ReadFile(r.file)
	r.must(err)
	r.open()
	own := map[string]string{"run_context": "ssh:me@box:2222", "max_tokens": "120", "tone": "brisk"}
	_, err = r.s.Start("new", own)
	r.must(err)
	r.h.Close()
	whole, err := os.ReadFile(r.file)
	r.must(err)
	if !bytes.HasPrefix(whole, before) {
		t.Fatal("the file was rewritten")
	}
	cuts := map[int]bool{len(before): true, len(whole): true}
	for i := len(before); i < len(whole); i++ {
		if whole[i] == '\n' {
			for _, c := range []int{i - 1, i, i + 1, i + 2} {
				if c >= len(before) && c <= len(whole) {
					cuts[c] = true
				}
			}
		}
	}
	whole1, none := 0, 0
	for cut := range cuts {
		file := filepath.Join(t.TempDir(), "s.trak")
		r.must(os.WriteFile(file, whole[:cut], 0o600))
		o := r.options()
		o.Settings[0].Default = "fake"
		s, h, err := Open(o, host.Options{File: file})
		if err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
		switch n := len(h.Sessions()); {
		case n == 0:
			none++
		case n == 1:
			whole1++
			if got := s.Values(1); got["run_context"] != own["run_context"] || got["max_tokens"] != own["max_tokens"] || got["tone"] != own["tone"] {
				t.Errorf("cut at %d of %d: the session without its values: %v", cut, len(whole), got)
			}
		default:
			t.Errorf("cut at %d: %d sessions", cut, n)
		}
		h.Close()
	}
	if whole1 == 0 || none == 0 {
		t.Errorf("%d cuts with the session, %d without", whole1, none)
	}
}
