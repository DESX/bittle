//go:build unix

package term

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
)

type buffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *buffer) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.b.Write(p) }
func (b *buffer) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

// rig runs a term with a scripted model, real bash, and pipes.
type rig struct {
	t     *testing.T
	in    *io.PipeWriter
	out   *buffer
	from  int // where the next wait looks
	ended chan error
}

func start(t *testing.T, o Options) *rig {
	in, w := io.Pipe()
	r := &rig{t: t, in: w, out: &buffer{}, ended: make(chan error, 1)}
	o.In, o.Out = in, r.out
	if o.Host == nil && o.File == "" {
		o.Dir = t.TempDir()
		o.File = filepath.Join(o.Dir, "t.trak")
	}
	go func() { r.ended <- Run(context.Background(), o) }()
	t.Cleanup(func() { w.Close(); in.Close() })
	return r
}

func (r *rig) line(s string) { fmt.Fprintln(r.in, s) }

// wait finds texts in the output, one after the other.
func (r *rig) wait(texts ...string) {
	r.t.Helper()
	for _, text := range texts {
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			out := r.out.String()
			if i := strings.Index(out[r.from:], text); i >= 0 {
				r.from += i + len(text)
				break
			}
			if time.Now().After(end) {
				r.t.Fatalf("no %q after\n%s\n=== from here ===\n%s", text, out[:r.from], out[r.from:])
			}
		}
	}
}

// all finds texts in the output in any order, as events of a program and of
// its done may come in either.
func (r *rig) all(texts ...string) {
	r.t.Helper()
	from, to := r.from, r.from
	for _, text := range texts {
		r.from = from
		r.wait(text)
		to = max(to, r.from)
	}
	r.from = to
}

// end waits for Run to return.
func (r *rig) end() error {
	r.t.Helper()
	select {
	case err := <-r.ended:
		return err
	case <-time.After(10 * time.Second):
		r.t.Fatalf("Run did not return\n%s", r.out)
		return nil
	}
}

// A message in, the reply as it streams, the program's output, the done, and
// the state; then :quit while a program runs.
func TestMessage(t *testing.T) {
	model := backend.NewFake(
		backend.Step{Text: "echo hello $((6*7))\nbittle done \"said hello\"", Parts: 2, Every: 400 * time.Millisecond},
		backend.Step{Text: "sleep 30"})
	defer model.Close()
	r := start(t, Options{Model: model})
	r.wait(":help lists", "-- session 1 main, idle")
	r.line("say hello")
	r.wait("[generating]", "[reply]\n")
	if strings.Contains(r.out.String(), "said hello") {
		t.Errorf("the reply came whole, not as it streamed:\n%s", r.out)
	}
	r.wait("echo hello $((6*7))\nbittle done \"said hello\"", "[running]")
	r.all("[program 1]\nhello 42\n", "[done] said hello")
	r.wait("[program 1 ended: exit code 0]", "[idle]")
	if p := model.Asked()[0].Messages; !strings.Contains(p[len(p)-1].Text, "user: say hello") {
		t.Errorf("prompt: %q", p)
	}
	r.line("::colon")
	r.wait("[reply]\nsleep 30", "[running]")
	if p := model.Asked()[1].Messages; !strings.Contains(p[len(p)-1].Text, "user: :colon") {
		t.Errorf("prompt: %q", p[len(p)-1].Text)
	}
	r.line(":help")
	r.wait(":new NAME")
	r.line(":nothing")
	r.wait("no command :nothing")
	began := time.Now()
	r.line(":quit")
	if err := r.end(); err != nil || time.Since(began) > 5*time.Second {
		t.Errorf("quit: %v after %v", err, time.Since(began))
	}
}

// Sessions: :new, :ls, :go; another session is heard of when it stops;
// :stop ends what runs.
func TestSessions(t *testing.T) {
	model := backend.Replies("sleep 30", "sleep 0.5; echo two; bittle done", "echo back; bittle done")
	defer model.Close()
	r := start(t, Options{Model: model})
	r.line("one")
	r.wait("[running]")
	r.line(":new")
	r.wait("usage: :new NAME")
	r.line(":new other")
	r.wait("-- session 2 other, idle")
	r.line("two")
	r.wait("[running]")
	r.line(":ls")
	r.wait("  1 main, running\n* 2 other, running\n")
	r.line(":go 1")
	r.wait("-- session 1 main, running", "[session 2 is idle]")
	if strings.Contains(r.out.String()[r.from:], "two\n") {
		t.Errorf("another session's output was printed:\n%s", r.out)
	}
	r.line(":go 7")
	r.wait(`no session "7"`)
	r.line(":stop")
	r.wait("[to the model] The user interrupted", "[program 1 ended: ", "[idle]")
	r.line(":go 2")
	r.wait("-- session 2 other, idle")
	r.line("again")
	r.wait("[program 2]\nback\n", "[idle]")
	r.in.Close() // the end of the input, with every session idle
	if err := r.end(); err != nil {
		t.Error(err)
	}
}

// The end of the input waits for the work it started; the agent's messages
// are printed; a second term on the same file is refused.
func TestEndOfInput(t *testing.T) {
	model := backend.Replies("bittle start 1 \"Counting\"\nsleep 0.5; seq 3\nbittle done \"three\"")
	defer model.Close()
	dir := t.TempDir()
	r := start(t, Options{Model: model, Dir: dir, File: filepath.Join(dir, "t.trak"), Messaging: true})
	r.wait("-- session 1")
	other := start(t, Options{Model: model, File: filepath.Join(dir, "t.trak")})
	if err := other.end(); err == nil {
		t.Error("a second term on the same file ran")
	}
	r.line("count")
	r.in.Close()
	r.wait("agent: Counting")
	r.all("[program 1]\n1\n2\n3\n", "[done] three")
	r.wait("[idle]")
	if err := r.end(); err != nil {
		t.Error(err)
	}
	if strings.Contains(r.out.String(), "agent: three") {
		t.Errorf("the last message twice:\n%s", r.out)
	}
}

// A broken session says why, when it is switched to and when it is sent a
// message.
func TestBroken(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "t.trak")
	model := backend.Replies()
	defer model.Close()
	spec := func(*host.Session) (host.Spec, error) { return host.Spec{Model: model, Runner: shell.Local()}, nil }
	h, err := host.Open(host.Options{File: file, Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	h.Start("fine")
	h.Close()
	h, err = host.Open(host.Options{File: file, Spec: func(*host.Session) (host.Spec, error) { return host.Spec{}, errors.New("no model here") }})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	r := start(t, Options{Host: h})
	r.wait("-- session 1 fine, broken", "no model here")
	r.line("hello")
	r.wait("[note] the message was not taken: ", "no model here")
	r.in.Close()
	if err := r.end(); err != nil {
		t.Error(err)
	}
	if len(model.Asked()) != 0 {
		t.Error("the model was asked")
	}
}

func TestOptions(t *testing.T) {
	if err := Run(context.Background(), Options{In: strings.NewReader(""), Out: io.Discard}); err == nil {
		t.Error("Run without a model ran")
	}
}
