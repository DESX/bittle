package backend

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/desx/bittle/host"
)

func TestFake(t *testing.T) {
	f := NewFake(
		Step{Text: "echo héllo; bittle done", Parts: 4, Every: 10 * time.Millisecond, Tokens: 77},
		Step{Err: errors.New("told to fail")},
	)
	defer f.Close()
	var parts []string
	began := time.Now()
	rep, err := f.Chat(context.Background(), hello, func(s string) { parts = append(parts, s) })
	if err != nil || rep.Text != "echo héllo; bittle done" || rep.Tokens != 77 || len(parts) != 4 || strings.Join(parts, "") != rep.Text {
		t.Errorf("%+v %v %q", rep, err, parts)
	}
	if d := time.Since(began); d < 40*time.Millisecond {
		t.Errorf("4 pieces 10 ms apart took %v", d)
	}
	if _, err := f.Chat(context.Background(), hello, func(string) {}); err == nil || err.Error() != "told to fail" {
		t.Errorf("fail: %v", err)
	}

	// Used up: it waits for ctx, as a model that never answers.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := f.Chat(ctx, hello, func(string) {}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("used up: %v", err)
	}
	f.Add(Step{Text: "later"})
	if rep, _ := f.Chat(context.Background(), hello, func(string) {}); rep.Text != "later" {
		t.Errorf("added: %q", rep.Text)
	}
	if a := f.Asked(); len(a) != 4 || a[0].System != "be brief" {
		t.Errorf("asked: %d", len(a))
	}

	m := Replies("one")
	m.More = func(r host.Request) Step { return Step{Text: fmt.Sprint("turn ", len(r.Messages))} }
	for _, want := range []string{"one", "turn 1"} {
		if rep, _ := m.Chat(context.Background(), hello, func(string) {}); rep.Text != want {
			t.Errorf("%q, not %q", rep.Text, want)
		}
	}
}

// A silent stream ends with ctx; a deaf model waits out its waits whatever
// ctx does, and a deaf stall ends only with Close.
func TestFakeStalls(t *testing.T) {
	f := NewFake(
		Step{Text: "sleep", Stall: true},
		Step{Text: "late", Parts: 2, Every: 100 * time.Millisecond, Deaf: true},
		Step{Text: "never", Stall: true, Deaf: true},
	)
	ctx, cancel := context.WithCancel(context.Background())
	var got string
	_, err := f.Chat(ctx, hello, func(s string) { got = s; go cancel() })
	if !errors.Is(err, context.Canceled) || got != "sleep" {
		t.Errorf("stall: %v %q", err, got)
	}
	began := time.Now()
	rep, err := f.Chat(ctx, hello, func(string) {})
	if err != nil || rep.Text != "late" || time.Since(began) < 200*time.Millisecond {
		t.Errorf("deaf: %+v %v after %v", rep, err, time.Since(began))
	}
	done := make(chan error)
	go func() {
		_, err := f.Chat(ctx, hello, func(string) {})
		done <- err
	}()
	select {
	case <-done:
		t.Fatal("a deaf stall ended with a cancelled ctx")
	case <-time.After(100 * time.Millisecond):
	}
	f.Close()
	if err := <-done; err == nil {
		t.Error("a closed stall gave a reply")
	}
}

// A stall has no end of its own: none of many ends before Close. A timer
// of -1, stopped after it was made, could fire first (Go 1.22).
func TestFakeStallNeverEndsAlone(t *testing.T) {
	const n = 1000
	ended := make(chan struct{}, n)
	fakes := make([]*Fake, n)
	for i := range fakes {
		fakes[i] = NewFake(Step{Text: "x", Stall: true, Deaf: true})
		go func(f *Fake) {
			f.Chat(context.Background(), hello, func(string) {})
			ended <- struct{}{}
		}(fakes[i])
	}
	time.Sleep(50 * time.Millisecond)
	if len(ended) > 0 {
		t.Errorf("%d of %d stalls ended on their own", len(ended), n)
	}
	for _, f := range fakes {
		f.Close()
	}
	for i := 0; i < n; i++ {
		<-ended
	}
}
