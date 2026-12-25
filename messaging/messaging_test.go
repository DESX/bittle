//go:build unix

package messaging_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/shell"
	trak "github.com/desx/trak/go"
)

type rig struct {
	t     *testing.T
	dir   string
	model *backend.Fake
	h     *host.Host
	s     *host.Session
}

// open runs a host with messaging, shell's local runner and the fake model,
// and sends the person's first message.
func open(t *testing.T, lim host.Limits, model *backend.Fake) *rig {
	return openWith(t, messaging.Module(), lim, model)
}

func openWith(t *testing.T, m host.Module, lim host.Limits, model *backend.Fake) *rig {
	r := &rig{t: t, dir: t.TempDir(), model: model}
	runner := shell.Runner(shell.Options{Workdir: r.dir, Folder: ".bittle/1"})
	h, err := host.Open(host.Options{File: filepath.Join(r.dir, "record.trak"), Modules: []host.Module{m},
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: model, Runner: runner, Limits: lim}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	r.h = h
	t.Cleanup(func() { model.Close(); h.Close() })
	if r.s, err = h.Start("test"); err != nil {
		t.Fatal(err)
	}
	r.s.Send("user", "go")
	return r
}

// messages reads the session's messages list.
func (r *rig) messages() []messaging.Message {
	l, err := r.h.File().Latest().List("sessions.0.messages")
	if err != nil {
		r.t.Fatal(err)
	}
	var out []messaging.Message
	for i := uint64(0); i < l.Count(); i++ {
		it, err := l.Item(int64(i))
		if err != nil {
			r.t.Fatal(err)
		}
		var m messaging.Message
		if err := it.(*trak.Object).Decode(&m); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// until waits for n messages and the session to be idle, or fails.
func (r *rig) until(n int) []messaging.Message {
	r.t.Helper()
	var got []messaging.Message
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if got = r.messages(); len(got) >= n && r.s.State() == "idle" {
			return got
		}
	}
	r.t.Fatalf("%d messages, the session %s: %+v; last prompt: %q", len(got), r.s.State(), got, last(r.model))
	return nil
}

// last is the newest prompt the model was given.
func last(f *backend.Fake) string {
	asked := f.Asked()
	m := asked[len(asked)-1].Messages
	return m[len(m)-1].Text
}

func TestMessages(t *testing.T) {
	r := open(t, host.Limits{}, backend.Replies(
		"#!/bin/bash\nbittle start 1 \"Writing the notes\" && echo after-start\nseq 1 5 > notes.txt\nbittle chat \"Wrote $(wc -l < notes.txt) lines\"\nbittle chat - <<'END'\nTwo lines,\nwith 'quotes'.\nEND\nbittle done \"notes.txt is ready\"",
		"bittle start 2 'Looking again'\nbittle done",
	))
	want := []messaging.Message{
		{Who: "agent", Kind: "start", Text: "Writing the notes", Program: 1, Prompt: 1},
		{Who: "agent", Kind: "chat", Text: "Wrote 5 lines", Program: 1, Prompt: 1},
		{Who: "agent", Kind: "chat", Text: "Two lines,\nwith 'quotes'.", Program: 1, Prompt: 1},
		{Who: "agent", Kind: "done", Text: "notes.txt is ready", Program: 1, Prompt: 1},
	}
	got := r.until(len(want))
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("message %d: %#v, not %#v", i, got[i], want[i])
		}
	}
	if b, _ := os.ReadFile(filepath.Join(r.dir, "notes.txt")); string(b) != "1\n2\n3\n4\n5\n" {
		t.Errorf("notes.txt: %q", b)
	}
	r.s.Send("user", "again")
	got = r.until(len(want) + 1)
	if m := got[len(want)]; m.Kind != "start" || m.Text != "Looking again" || m.Program != 2 || m.Prompt != 2 {
		t.Errorf("second start: %+v", m)
	}
	if len(got) != len(want)+1 {
		t.Errorf("done without text added a message: %+v", got[len(want)+1:])
	}
	// In bash the start call did nothing and succeeded: the prompt for the
	// second reply has program 1's output.
	if p := last(r.model); !strings.Contains(p, "after-start") || !strings.Contains(p, "exit code 0") {
		t.Errorf("the start call did not succeed as a no-op: %q", p)
	}
}

// done's and blocked's TEXT is the last message, and a reply that is only
// one of them needs no start call.
func TestLastMessage(t *testing.T) {
	for _, c := range []struct{ reply, kind, text string }{
		{"bittle start 1 \"Checking\"\nbittle blocked \"Which branch, main or dev?\"\necho after", "blocked", "Which branch, main or dev?"},
		{"bittle blocked 'Which file?'", "blocked", "Which file?"},
		{"bittle done \"Hello.\"", "done", "Hello."},
		{"bittle done - <<'END'\nTwo\nlines\nEND", "done", "Two\nlines"},
	} {
		r := open(t, host.Limits{}, backend.Replies(c.reply))
		got := r.until(1)
		if m := got[len(got)-1]; m.Kind != c.kind || m.Text != c.text || m.Program != 1 || m.Prompt != 1 {
			t.Errorf("%q: %+v", c.reply, got)
		}
		if n := len(r.model.Asked()); n != 1 {
			t.Errorf("%q: the model was asked %d times; the task should have ended", c.reply, n)
		}
	}
}

// Each done event keeps its own kind, though blocked's flag is set before
// the host's done event before it is told; messages lose control
// characters. (A hostile review's findings.)
func TestKindsInOrder(t *testing.T) {
	r := open(t, host.Limits{}, backend.Replies("bittle start 1 \"Asking\"\nbittle chat $'\\e[2Kclean'\nbittle done first; bittle blocked second"))
	got := r.until(4)
	want := []string{"start Asking", "chat [2Kclean", "done first", "blocked second"}
	for i, w := range want {
		if i >= len(got) || got[i].Kind+" "+got[i].Text != w {
			t.Fatalf("message %d: %+v, want %q", i, got, w)
		}
	}
}

// A refused reply does not run, and its problem is in the next prompt.
func TestRefusal(t *testing.T) {
	r := open(t, host.Limits{}, backend.Replies("touch made\nbittle start 1 \"Making\"", "bittle start 1 \"Listing\"\nls\nbittle done \"listed\""))
	got := r.until(2)
	if got[0].Text != "Listing" || got[0].Program != 1 || got[0].Prompt != 2 {
		t.Errorf("messages: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "made")); err == nil {
		t.Error("the refused reply ran")
	}
	if p := r.model.Asked()[1].Messages; !strings.Contains(p[len(p)-1].Text, "Your last reply was not run: The start call must be the first line of the reply, but yours is on line 2") {
		t.Errorf("the problem is not in the next prompt: %q", p[len(p)-1].Text)
	}
}

// LEVEL sets when the job is first looked at.
func TestLevel(t *testing.T) {
	if messaging.Levels() != [4]int{10, 30, 120, 240} || !strings.Contains(messaging.Module().Prompt, "1 up to 10 s, 2 up to 30 s") {
		t.Error("the default levels")
	}
	fast := messaging.New(messaging.Options{Levels: [4]int{1, 30, 120, 240}})
	if !strings.Contains(fast.Prompt, "1 up to 1 s") {
		t.Errorf("the prompt does not name the levels: %q", fast.Prompt)
	}
	lim := host.Limits{WatchdogMin: 100 * time.Millisecond}
	r := openWith(t, fast, lim, backend.Replies("bittle start 1 \"Napping\"\nsleep 2.5\nbittle done \"Up\"", "echo fine; bittle ok"))
	r.until(2)
	if a := r.model.Asked(); len(a) != 2 || a[1].Kind != "watchdog" {
		t.Errorf("level 1 (1 s) got no watchdog turn: %d requests", len(a))
	}
	r = openWith(t, fast, lim, backend.Replies("bittle start 2 \"Napping\"\nsleep 2.5\nbittle done \"Up\""))
	r.until(2)
	if a := r.model.Asked(); len(a) != 1 {
		t.Errorf("level 2 (30 s) got a watchdog turn: %d requests", len(a))
	}
}

// A watchdog reply needs no start call, and answers the person with chat
// while the job goes on.
func TestWatchdogChat(t *testing.T) {
	lim := host.Limits{Grace: 200 * time.Millisecond, WatchdogMin: 100 * time.Millisecond}
	r := open(t, lim, backend.Replies("bittle start 2 \"Sleeping\"\nsleep 2\nbittle done \"Slept\"",
		"bittle chat \"Still sleeping, about half done.\"; bittle ok"))
	for end := time.Now().Add(5 * time.Second); r.s.State() != "running" && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	r.s.Send("user", "how is it going?")
	want := []messaging.Message{
		{Who: "agent", Kind: "start", Text: "Sleeping", Program: 1, Prompt: 1},
		{Who: "agent", Kind: "chat", Text: "Still sleeping, about half done.", Program: 3, Prompt: 2, Watchdog: true},
		{Who: "agent", Kind: "done", Text: "Slept", Program: 1, Prompt: 1},
	}
	got := r.until(3)
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("message %d: %+v, not %+v", i, got[i], want[i])
		}
	}
	a := r.model.Asked()
	if a[1].Kind != "watchdog" || !strings.Contains(a[1].Messages[len(a[1].Messages)-1].Text, "how is it going?") {
		t.Errorf("the watchdog turn: %+v", a[1])
	}
	if !strings.Contains(a[0].System, "let the program go on unless the message asks you to stop it") {
		t.Errorf("the system prompt: %q", a[0].System)
	}
}

// done and blocked with the same text keep their kinds in the order of
// their calls, one after the other or at once; done is messaging's too.
func TestSameText(t *testing.T) {
	for _, c := range []struct {
		reply string
		kinds []string // of the messages after start
	}{
		{"bittle start 1 \"Asking\"\nbittle done same; bittle blocked same", []string{"done", "blocked"}},
		{"bittle start 1 \"Asking\"\nbittle blocked same; bittle done same", []string{"blocked", "done"}},
		{"bittle start 1 \"Asking\"\nbittle blocked same; bittle blocked same; bittle done same", []string{"blocked", "blocked", "done"}},
	} {
		r := open(t, host.Limits{}, backend.Replies(c.reply))
		got := r.until(1 + len(c.kinds))
		for i, k := range c.kinds {
			if m := got[1+i]; m.Kind != k || m.Text != "same" {
				t.Errorf("%q: message %d is %+v, want %s", c.reply, 1+i, m, k)
			}
		}
	}
	// At once: each done event is one call's, so there is one of each.
	r := open(t, host.Limits{}, backend.Replies("bittle start 1 \"Asking\"\nfor i in 1 2 3 4 5 6 7 8; do bittle done same & bittle blocked same & done; wait"))
	got := r.until(17)
	n := map[string]int{}
	for _, m := range got[1:] {
		n[m.Kind]++
	}
	if n["done"] != 8 || n["blocked"] != 8 {
		t.Errorf("at once: %v", n)
	}
}

// A chat from a program that has ended has its program's prompt. shell
// refuses such a call, so this runner ends each program at once and the
// test calls as a job left behind would.
func TestChatAfterEnd(t *testing.T) {
	model := backend.Replies("bittle start 1 \"Leaving a job behind\"\ntrue", "bittle start 1 \"Again\"\ntrue")
	cmds := make(chan host.Commands, 1)
	dir := t.TempDir()
	h, err := host.Open(host.Options{File: filepath.Join(dir, "record.trak"), Modules: []host.Module{messaging.Module()},
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: model, Runner: func(c host.RunnerConfig) (host.Runner, error) {
				cmds <- c.Commands
				return quick{}, nil
			}}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { model.Close(); h.Close() })
	r := &rig{t: t, dir: dir, model: model, h: h}
	if r.s, err = h.Start("test"); err != nil {
		t.Fatal(err)
	}
	r.s.Send("user", "go")
	count := func(n int) []messaging.Message { // the session waits for a reply that never comes
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if got := r.messages(); len(got) >= n {
				return got
			}
		}
		t.Fatalf("not %d messages: %+v", n, r.messages())
		return nil
	}
	count(2) // the second start: the session has gone on
	var out strings.Builder
	if code := (<-cmds)(1, []string{"chat", "from the background"}, strings.NewReader(""), &out); code != 0 {
		t.Fatalf("chat: %d %q", code, out.String())
	}
	if m := count(3)[2]; m.Kind != "chat" || m.Program != 1 || m.Prompt != 1 {
		t.Errorf("the late chat: %+v", m)
	}
}

// quick runs each program as one that ends at once.
type quick struct{}

func (quick) Run(int, string, []string) (host.Job, error) {
	d := make(chan struct{})
	close(d)
	return over(d), nil
}
func (quick) Close() error { return nil }

type over chan struct{}

func (over) File() string            { return "" }
func (over) Output(func([]byte))     {}
func (over) Size() int64             { return 0 }
func (j over) Done() <-chan struct{} { return j }
func (over) Result() host.Result     { return host.Result{} }
func (over) Kill()                   {}

// A message that can't be recorded is a note to the person.
func TestNotRecorded(t *testing.T) {
	m := messaging.Module()
	m.Session, m.Types = "", "" // no messages list: every append fails
	model := backend.Replies("bittle start 1 \"Lost\"\nbittle done \"lost too\"")
	notes := make(chan string, 8)
	r := &rig{t: t, dir: t.TempDir(), model: model}
	runner := shell.Runner(shell.Options{Workdir: r.dir, Folder: ".bittle/1"})
	h, err := host.Open(host.Options{File: filepath.Join(r.dir, "record.trak"), Modules: []host.Module{m}, Logf: func(string, ...any) {},
		Spec: func(*host.Session) (host.Spec, error) { return host.Spec{Model: model, Runner: runner}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { model.Close(); h.Close() })
	h.Subscribe(func(e host.Event) {
		if e.Kind == "note" {
			notes <- e.Text
		}
	})
	s, err := h.Start("test")
	if err != nil {
		t.Fatal(err)
	}
	s.Send("user", "go")
	for _, kind := range []string{"start", "done"} {
		select {
		case n := <-notes:
			if !strings.Contains(n, "the agent's "+kind+" message was not recorded") {
				t.Errorf("note: %q", n)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no note for the %s message", kind)
		}
	}
}

// Read gives the message an event tells of, and nothing for other events.
func TestRead(t *testing.T) {
	r := open(t, host.Limits{}, backend.Replies("bittle done \"Read me.\""))
	r.until(1)
	v := r.h.File().Latest()
	l, err := v.List("sessions.0.messages")
	if err != nil {
		t.Fatal(err)
	}
	it, _ := l.Item(0)
	path := it.(*trak.Object).Path()
	if m, ok, err := messaging.Read(r.h, host.Event{Session: 1, Kind: "messages", Path: path}); !ok || err != nil || m.Text != "Read me." {
		t.Errorf("Read: %+v %v %v", m, ok, err)
	}
	if _, ok, _ := messaging.Read(r.h, host.Event{Kind: "programs"}); ok {
		t.Error("Read took a programs event")
	}
	if _, ok, err := messaging.Read(r.h, host.Event{Kind: "messages", Path: "sessions.0.messages.9"}); !ok || err == nil {
		t.Error("Read of a missing item gave no error")
	}
}

// A watchdog program's start call is no message, and sets no watchdog time:
// only a job starts a task.
func TestWatchdogStartIsNoMessage(t *testing.T) {
	lim := host.Limits{Grace: 200 * time.Millisecond, WatchdogMin: 100 * time.Millisecond}
	r := open(t, lim, backend.Replies("bittle start 2 \"Sleeping\"\nsleep 1\nbittle done \"Slept\"",
		"bittle start 1 \"Peeking\"\nbittle ok"))
	for end := time.Now().Add(5 * time.Second); r.s.State() != "running" && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	r.s.Send("user", "how is it going?")
	got := r.until(2)
	if len(r.model.Asked()) < 2 {
		t.Fatal("no watchdog turn")
	}
	for _, m := range got {
		if m.Text == "Peeking" {
			t.Errorf("a watchdog program's start was recorded: %+v", got)
		}
	}
}
