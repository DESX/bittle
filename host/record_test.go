//go:build unix

package host

import (
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	trak "github.com/desx/trak/go"
)

// The host's clock never goes back, also over a restart after the machine's
// clock went back: it starts from the latest time of any session's record,
// not of the last one read.
func TestClockNeverGoesBack(t *testing.T) {
	r := newRig(t, "echo a; bittle done", "echo b; bittle done")
	var clock atomic.Int64
	clock.Store(time.Now().Add(time.Hour).UnixMilli())
	open := func() *Host {
		h, err := Open(Options{File: filepath.Join(r.dir, "record.trak"), Now: func() time.Time { return time.UnixMilli(clock.Load()) },
			Spec: func(*Session) (Spec, error) {
				return Spec{Model: r.model, Runner: newRunner(t, r.dir), Limits: r.lim}, nil
			}})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := open()
	one, _ := h.Start("one")
	two, _ := h.Start("two")
	two.Send("user", "go") // session 2's record ends first ...
	waitFor(t, "session 2's request", func() bool { return r.model.count() == 1 })
	r.until(two, "idle")
	clock.Add(10 * 60 * 1000)
	one.Send("user", "go") // ... and session 1's ten minutes later
	waitFor(t, "session 1's request", func() bool { return r.model.count() == 2 })
	r.until(one, "idle")
	h.call(func() {})
	latest := lastNow(t, h.File(), 0)
	h.Close()

	clock.Store(time.Now().UnixMilli()) // the machine's clock went back an hour
	r.model.mu.Lock()
	r.model.replies = []string{"echo c; bittle done"}
	r.model.mu.Unlock()
	h = open()
	defer h.Close()
	two = h.Session(2)
	two.Send("user", "again")
	waitFor(t, "the request after the restart", func() bool { return r.model.count() == 3 })
	r.until(two, "idle")
	h.call(func() {})
	if now := lastNow(t, h.File(), 1); now < latest {
		t.Errorf("session 2's newest event is at %d, before session 1's last %d", now, latest)
	}
}

// lastNow is the time of a session's last event.
func lastNow(t *testing.T, f *trak.Writer, session int) int {
	t.Helper()
	v, ok, err := last[struct{ Now int }](f.Latest(), fmt.Sprintf("sessions.%d.events", session))
	if err != nil || !ok {
		t.Fatalf("no events: %v", err)
	}
	return v.Now
}

// A reply that names a prompt the record does not have, as a damaged or
// hand-edited record may, is left out when the session loads.
func TestReplyPastTheLastPrompt(t *testing.T) {
	r := newRig(t, "echo a; bittle done")
	h := r.open()
	s, _ := h.Start("one")
	s.Send("user", "go")
	waitFor(t, "a request", func() bool { return r.model.count() == 1 })
	r.until(s, "idle")
	prompts := count(h, "prompts")
	h.Close()

	w, err := trak.OpenWriter(filepath.Join(r.dir, "record.trak"), schema(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []int{prompts, prompts + 5} {
		if _, err := w.Append("sessions.0.replies", map[string]any{"prompt": p, "use": "run", "tokens": 0, "text": "echo stray"}); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	h = r.open()
	defer h.Close()
	if s := h.Session(1); s == nil || s.State() != "idle" {
		t.Fatalf("the session did not load as it was: %v", s)
	}
}
