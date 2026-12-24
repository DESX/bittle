package backend

import (
	"context"
	"sync"
	"time"

	"github.com/desx/bittle/host"
)

// Step is one scripted reply of a Fake.
type Step struct {
	Text   string        // the reply
	Parts  int           // the pieces it streams in; 0 or 1: one
	Every  time.Duration // the wait before each piece
	Tokens int           // the context size the reply reports
	Err    error         // the request fails with this, after the pieces
	Stall  bool          // after the pieces nothing more comes, until ctx ends
	Deaf   bool          // the model ignores ctx: it waits every wait out, and a stall until Close
}

// Fake is a scripted model for tests and examples. It answers each request
// with the next step of its script, in order, and records what it was asked.
// When the script is used up it asks More, and without More it waits for ctx
// to end, as a model that never answers.
type Fake struct {
	More func(r host.Request) Step // set before the first Chat; nil: wait

	mu     sync.Mutex
	steps  []Step
	asked  []host.Request
	closed chan struct{}
	once   sync.Once
}

// NewFake returns a Fake with the given script.
func NewFake(steps ...Step) *Fake {
	return &Fake{steps: steps, closed: make(chan struct{})}
}

// Replies returns a Fake whose script is these replies, each sent whole.
func Replies(texts ...string) *Fake {
	f := NewFake()
	for _, t := range texts {
		f.steps = append(f.steps, Step{Text: t})
	}
	return f
}

// Add appends to the script.
func (f *Fake) Add(steps ...Step) {
	f.mu.Lock()
	f.steps = append(f.steps, steps...)
	f.mu.Unlock()
}

// Asked returns the requests so far, the latest last.
func (f *Fake) Asked() []host.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]host.Request(nil), f.asked...)
}

// Close ends every wait, a deaf one too, so a test leaves no goroutine behind.
func (f *Fake) Close() { f.once.Do(func() { close(f.closed) }) }

// Chat answers with the next step.
func (f *Fake) Chat(ctx context.Context, r host.Request, part func(text string)) (host.Reply, error) {
	f.mu.Lock()
	f.asked = append(f.asked, r)
	var s Step
	next := len(f.steps) > 0
	if next {
		s, f.steps = f.steps[0], f.steps[1:]
	}
	f.mu.Unlock()
	if !next && f.More == nil {
		select {
		case <-ctx.Done():
			return host.Reply{}, ctx.Err()
		case <-f.closed:
			return host.Reply{}, context.Canceled
		}
	}
	if !next {
		s = f.More(r)
	}
	// stop is what ends a wait early: ctx for a model that listens, only
	// Close for a deaf one.
	stop := ctx.Done()
	if s.Deaf {
		stop = nil
	}
	wait := func(d time.Duration) error {
		var end <-chan time.Time // nil for a stall: no end of its own
		if d >= 0 {
			t := time.NewTimer(d)
			defer t.Stop()
			end = t.C
		}
		select {
		case <-end:
			return nil
		case <-stop:
			return ctx.Err()
		case <-f.closed:
			return context.Canceled
		}
	}
	for _, p := range split(s.Text, s.Parts) {
		if s.Every > 0 {
			if err := wait(s.Every); err != nil {
				return host.Reply{}, err
			}
		}
		part(p)
	}
	if s.Stall {
		if err := wait(-1); err != nil {
			return host.Reply{}, err
		}
	}
	if s.Err != nil {
		return host.Reply{}, s.Err
	}
	return host.Reply{Text: s.Text, Tokens: s.Tokens}, nil
}

// split cuts text into n pieces of about the same length, on rune bounds.
func split(text string, n int) []string {
	runes := []rune(text)
	if n < 1 {
		n = 1
	}
	if n > len(runes) {
		n = len(runes)
	}
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, string(runes[i*len(runes)/n:(i+1)*len(runes)/n]))
	}
	return out
}

var _ host.Model = (*Fake)(nil)
