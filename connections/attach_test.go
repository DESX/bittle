package connections

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/desx/bittle/host"
)

type noRunner struct{}

func (noRunner) Run(int, string, []string) (host.Job, error) { return nil, errors.New("no runs") }
func (noRunner) Close() error                                { return nil }

// attached opens a host with the module, whose sessions' Spec asks Model
// on the loop, and attaches it.
func attached(t *testing.T, file string) (*Connections, *host.Host) {
	t.Helper()
	c := New(Options{})
	h, err := host.Open(host.Options{File: file, Modules: []host.Module{c.Module()}, Spec: func(*host.Session) (host.Spec, error) {
		m, err := c.Model("")
		return host.Spec{Model: m, Runner: func(host.RunnerConfig) (host.Runner, error) { return noRunner{}, nil }}, err
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	if err := c.Attach(h); err != nil {
		t.Fatal(err)
	}
	return c, h
}

// Through the host: each change has its event, a rename is one group of
// two items, and the record reads back after a restart.
func TestAttachEvents(t *testing.T) {
	e := newEndpoint(t)
	file := filepath.Join(t.TempDir(), "r.trak")
	c, h := attached(t, file)
	var mu sync.Mutex
	var got []host.Event
	h.Subscribe(func(ev host.Event) {
		if ev.Kind == "root.connections" {
			mu.Lock()
			got = append(got, ev)
			mu.Unlock()
		}
	})
	steps := []struct {
		name   string
		do     func() error
		events int // after the step, in all
	}{
		{"add", func() error { _, err := c.Put("", Def{Name: "a", URL: e.URL, Method: "none"}); return err }, 1},
		{"edit", func() error { _, err := c.Put("a", Def{Name: "a", URL: e.URL, Model: "m", Method: "none"}); return err }, 2},
		{"rename", func() error { _, err := c.Put("a", Def{Name: "b", URL: e.URL, Method: "none"}); return err }, 4},
		{"a logout, which records nothing", func() error { _, err := c.Logout("b"); return err }, 4},
		{"refused", func() error {
			if _, err := c.Put("", Def{Name: "bad", URL: "ftp://x", Method: "none"}); err == nil {
				return errors.New("taken")
			}
			return nil
		}, 4},
		{"delete", func() error { return c.Delete("b") }, 5},
		{"add again", func() error { _, err := c.Put("", Def{Name: "c", URL: e.URL, Method: "none"}); return err }, 6},
	}
	for _, s := range steps {
		if err := s.do(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		deadline := time.Now().Add(time.Second)
		for {
			mu.Lock()
			n := len(got)
			mu.Unlock()
			if n == s.events {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d events, want %d", s.name, n, s.events)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	mu.Lock()
	for i, ev := range got {
		if ev.Session != 0 || ev.Version == 0 || i > 0 && ev.Version <= got[i-1].Version {
			t.Errorf("event %d: %+v", i, ev)
		}
	}
	mu.Unlock()
	// The rename's two items are one group.
	o, _ := h.File().Latest().Object("connections.2")
	if a, err := o.Created(); err != nil || !a.More {
		t.Errorf("the rename's removal: %+v, %v", a, err)
	}
	h.Close()
	c2, _ := attached(t, file)
	if l := c2.List(); len(l) != 1 || l[0].Name != "c" {
		t.Errorf("after a restart: %+v", l)
	}
}

// Put before Attach is refused; Model takes any name until then.
func TestBeforeAttach(t *testing.T) {
	c := New(Options{})
	if _, err := c.Put("", Def{Name: "a", URL: "http://127.0.0.1:1", Method: "none"}); err == nil {
		t.Error("Put before Attach")
	}
	if _, err := c.Model("any"); err != nil {
		t.Error(err)
	}
}

// The default connection, Model(""): the first by name that needs no
// login, else the first by name, looked up at each request.
func TestDefault(t *testing.T) {
	e := newEndpoint(t)
	c, _ := attached(t, filepath.Join(t.TempDir(), "r.trak"))
	m, err := c.Model("")
	if err != nil {
		t.Fatal(err)
	}
	ask := func() error {
		_, err := m.Chat(context.Background(), host.Request{Messages: []host.Message{{Role: "user", Text: "hi"}}}, func(string) {})
		return err
	}
	if err := ask(); err == nil || c.Default() != "" {
		t.Errorf("with none: %v, %q", err, c.Default())
	}
	for _, s := range []struct {
		name string
		do   func() error
		want string
	}{
		{"one that needs a login", func() error { _, err := c.Put("", Def{Name: "b", URL: e.URL, Method: "bearer"}); return err }, "b"},
		{"a ready one after it by name", func() error { _, err := c.Put("", Def{Name: "c", URL: e.URL, Method: "none"}); return err }, "c"},
		{"the first logs in", func() error {
			_, err := c.Login(context.Background(), "b", map[string]string{"key": secret})
			return err
		}, "b"},
		{"one before it, not ready", func() error { _, err := c.Put("", Def{Name: "a", URL: e.URL, Method: "bearer"}); return err }, "b"},
		{"the first is deleted", func() error { return c.Delete("b") }, "c"},
	} {
		if err := s.do(); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		if got := c.Default(); got != s.want {
			t.Errorf("%s: default %q, want %q", s.name, got, s.want)
		}
	}
	if err := ask(); err != nil {
		t.Errorf("a request to the default: %v", err)
	}
}

// A subscriber that reads the module on each root.connections event sees
// the change: memory changes before the event is told.
func TestEventSeesMemory(t *testing.T) {
	e := newEndpoint(t)
	c, h := attached(t, filepath.Join(t.TempDir(), "r.trak"))
	read := make(chan string, 1)
	h.Subscribe(func(ev host.Event) {
		if ev.Kind != "root.connections" {
			return
		}
		at := h.File().Latest()
		name, _ := at.Text(ev.Path + ".name")
		removed, _ := at.Get(ev.Path + ".removed")
		_, gerr := c.Get(name)
		read <- fmt.Sprintf("%s %v %v", name, removed, gerr == nil)
	})
	want := func(what, got string) {
		t.Helper()
		select {
		case s := <-read:
			if s != got {
				t.Errorf("%s: read %q, want %q", what, s, got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no event", what)
		}
	}
	for i := range 150 {
		name := fmt.Sprint("c", i)
		if _, err := c.Put("", Def{Name: name, URL: e.URL, Method: "none"}); err != nil {
			t.Fatal(err)
		}
		want("put", name+" false true")
		if err := c.Delete(name); err != nil {
			t.Fatal(err)
		}
		want("delete", name+" true false")
	}
}

// A failing connection stays the default: one failed request never moves
// the default's sessions to another connection. One that needs a login is
// passed over.
func TestDefaultKeepsFailing(t *testing.T) {
	a, b := newEndpoint(t), newEndpoint(t)
	c, _ := attached(t, filepath.Join(t.TempDir(), "r.trak"))
	if _, err := c.Put("", Def{Name: "a", URL: a.URL, Method: "bearer"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Put("", Def{Name: "b", URL: b.URL, Method: "none"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Login(context.Background(), "a", map[string]string{"key": secret}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct {
		name   string
		status int
		state  string
		want   string
	}{
		{"ready", 200, Ready, "a"},
		{"a server error", 500, Failing, "a"},
		{"a quota error", 429, Failing, "a"},
		{"ready again", 200, Ready, "a"},
		{"the login is refused", 401, NeedsLogin, "b"},
	} {
		a.set(s.status)
		if v, _ := c.Check(context.Background(), "a"); v.State != s.state {
			t.Errorf("%s: state %q, want %q", s.name, v.State, s.state)
		}
		if got := c.Default(); got != s.want {
			t.Errorf("%s: default %q, want %q", s.name, got, s.want)
		}
	}
}
