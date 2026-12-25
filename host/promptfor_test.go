//go:build unix

package host

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// PromptFor is asked before each request, and its text goes after the
// module's Prompt, with {P} as the prefix; "" adds nothing.
func TestPromptFor(t *testing.T) {
	r := newRig(t, "echo one", "echo two; bittle done", "echo three; bittle done")
	var style atomic.Value
	style.Store("Write short cards.")
	var asked atomic.Int32
	r.mods = []Module{{Name: "cards", Prompt: "Cards are kept for the user.", PromptFor: func(s *Session) string {
		asked.Add(1)
		if s == nil || s.Number() != 1 {
			t.Errorf("PromptFor got %v", s)
		}
		return style.Load().(string)
	}}, {Name: "quiet", PromptFor: func(*Session) string { return "" }}}
	h := r.open()
	defer h.Close()
	s, _ := h.Start("one")
	s.Send("user", "go")
	for end := time.Now().Add(5 * time.Second); r.model.count() < 2 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	r.until(s, "idle")
	sys := r.model.last().System
	if !strings.HasSuffix(sys, "Cards are kept for the user.\n\nWrite short cards.") {
		t.Errorf("system prompt ends %q", sys[max(0, len(sys)-80):])
	}
	style.Store("Write long cards; call {P} done at the end.")
	s.Send("user", "again")
	for end := time.Now().Add(5 * time.Second); r.model.count() < 3 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	r.until(s, "idle")
	if sys := r.model.last().System; !strings.HasSuffix(sys, "Cards are kept for the user.\n\nWrite long cards; call bittle done at the end.") {
		t.Errorf("after the change the system prompt ends %q", sys[max(0, len(sys)-80):])
	}
	if n := asked.Load(); int(n) != r.model.count() {
		t.Errorf("PromptFor was asked %d times for %d requests", n, r.model.count())
	}
}

// A job lost with the host: the model is pointed to its file, and shown what
// it wrote, which the host reads from it.
func TestResumeLostOutput(t *testing.T) {
	r := newRig(t, "for i in 1 2 3 4 5; do echo line $i; done; sleep 30")
	h := r.open()
	s, _ := h.Start("one")
	s.Send("user", "go")
	r.until(s, "running")
	file := filepath.Join(r.dir, "1.out")
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if b, _ := os.ReadFile(file); strings.Count(string(b), "\n") == 5 {
			break
		}
	}
	h.Close()

	r.model.mu.Lock()
	r.model.replies = []string{"echo back; bittle done"}
	r.model.mu.Unlock()
	h = r.open()
	defer h.Close()
	s = h.Session(1)
	for end := time.Now().Add(5 * time.Second); r.model.count() < 2 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	r.until(s, "idle")
	p := r.model.last().Messages
	told := p[len(p)-1].Text
	want := "lost: the host stopped while it ran. What it wrote before that is in " + file + ". It is:\n  line 1\n  line 2\n  line 3\n  line 4\n  line 5"
	if !strings.Contains(told, want) || strings.Contains(told, "empty") {
		t.Errorf("told %q\nwant %q", told, want)
	}
}
