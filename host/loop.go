package host

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	trak "github.com/desx/trak/go"
)

// Host keeps the sessions of one trak file. Everything that changes a session
// happens on one goroutine, the loop; other goroutines post to it.
type Host struct {
	o      Options
	file   *trak.Writer
	base   int // the clock never goes back past this, in ms since 1970
	prefix string
	words  []string

	mu       sync.Mutex
	queue    []func()
	wake     chan struct{}
	sessions []*Session
	subs     map[int]func(Event)
	nextSub  int
	closed   bool
	stopped  chan struct{}
}

// Open opens or creates the file, and resumes the sessions in it.
func Open(o Options) (*Host, error) {
	if o.File == "" || o.Spec == nil {
		return nil, errors.New("host: Options needs File and Spec")
	}
	if o.Prefix == "" {
		o.Prefix = "bittle"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if err := os.MkdirAll(filepath.Dir(o.File), 0o700); err != nil {
		return nil, err
	}
	w, err := trak.OpenWriter(o.File, schema(o.Modules), &trak.Options{Now: o.Now})
	if err != nil {
		return nil, err
	}
	h := &Host{o: o, file: w, prefix: o.Prefix, wake: make(chan struct{}, 1), subs: map[int]func(Event){}, stopped: make(chan struct{})}
	for _, m := range o.Modules {
		h.words = append(h.words, m.Words...)
	}
	if err := h.load(); err != nil {
		w.Close()
		return nil, err
	}
	for _, s := range h.sessions {
		s.resume()
	}
	go h.loop()
	return h, nil
}

// now is the clock in ms since 1970. It never goes back.
func (h *Host) now() int {
	h.base = max(h.base, int(h.o.Now().UnixMilli()))
	return h.base
}

// post runs f on the loop, after what is queued. It never blocks, so it may be
// called from the loop itself.
func (h *Host) post(f func()) {
	h.mu.Lock()
	h.queue = append(h.queue, f)
	h.mu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// call runs f on the loop and waits for it.
func (h *Host) call(f func()) {
	done := make(chan struct{})
	h.post(func() { f(); close(done) })
	select {
	case <-done:
	case <-h.stopped:
	}
}

func (h *Host) loop() {
	defer close(h.stopped)
	for {
		h.mu.Lock()
		q := h.queue
		h.queue = nil
		h.mu.Unlock()
		for _, f := range q {
			f()
		}
		h.mu.Lock()
		closed := h.closed
		h.mu.Unlock()
		if closed {
			return
		}
		next := 0
		for _, s := range h.sessions {
			s.expire()
			if t := s.m.Next(); t != 0 && (next == 0 || t < next) {
				next = t
			}
		}
		var due <-chan time.Time
		if next != 0 {
			due = time.After(time.Duration(next-h.now()+1) * time.Millisecond)
		}
		select {
		case <-h.wake:
		case <-due:
		}
	}
}

// Start makes a new session.
func (h *Host) Start(name string) (*Session, error) {
	var s *Session
	var err error
	h.call(func() {
		n := len(h.sessions) + 1
		if _, err = h.file.Append("sessions", map[string]any{}); err != nil {
			return
		}
		s = newSession(h, n)
		if err = s.configure(); err != nil {
			s = nil
			return
		}
		h.mu.Lock()
		h.sessions = append(h.sessions, s)
		h.mu.Unlock()
		s.rename(name)
	})
	if s == nil && err == nil {
		err = errors.New("host: closed")
	}
	return s, err
}

// Session is session n, counted from 1, or nil.
func (h *Host) Session(n int) *Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n < 1 || n > len(h.sessions) {
		return nil
	}
	return h.sessions[n-1]
}

// Sessions are all of them, in order.
func (h *Host) Sessions() []*Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*Session(nil), h.sessions...)
}

// File is the record, for reading.
func (h *Host) File() *trak.Writer { return h.file }

// Subscribe calls fn after each event, on the loop or on the goroutine that
// caused it. fn must not block.
func (h *Host) Subscribe(fn func(Event)) (cancel func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id := h.nextSub
	h.nextSub++
	h.subs[id] = fn
	return func() {
		h.mu.Lock()
		delete(h.subs, id)
		h.mu.Unlock()
	}
}

func (h *Host) publish(e Event) {
	for _, m := range h.o.Modules {
		if m.Events != nil {
			m.Events(e)
		}
	}
	h.mu.Lock()
	subs := make([]func(Event), 0, len(h.subs))
	for _, fn := range h.subs {
		subs = append(subs, fn)
	}
	h.mu.Unlock()
	for _, fn := range subs {
		fn(e)
	}
}

// Close ends what runs and closes the file. The record says what was running,
// so the next Open reports it as over.
func (h *Host) Close() error {
	h.call(func() {
		for _, s := range h.sessions {
			s.shutDown()
		}
		h.mu.Lock()
		h.closed = true
		h.mu.Unlock()
	})
	<-h.stopped
	return h.file.Close()
}

// append records one item. A host that can't record says so; it can't go on
// keeping its promise, so the session is stopped.
func (h *Host) append(s *Session, list string, v any) string {
	a, err := h.file.Append(s.Path()+"."+list, v)
	if err != nil {
		h.o.Logf("can't record %s of session %d: %v", list, s.n, err)
		return ""
	}
	h.publish(Event{Session: s.n, Kind: list, Path: a.Path})
	return a.Path
}

func (h *Host) logf(format string, args ...any) { h.o.Logf(format, args...) }

var errClosed = fmt.Errorf("host: closed")
