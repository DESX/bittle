package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	trak "github.com/desx/trak/go"
)

// Host keeps the sessions of one trak file. Everything that changes a session
// happens on one goroutine, the loop; other goroutines post to it. Nothing on
// the loop waits for a model, a runner or a subscriber.
type Host struct {
	o      Options
	file   *trak.Writer
	base   int // the clock never goes back past this, in ms since 1970
	prefix string
	words  []string
	roots  map[string]bool // the root lists of the modules, for Append

	// The loop's own: the record group of the task that runs, the sessions it
	// wrote to, and what is told once the group is written.
	g       *trak.Group
	gerr    error
	touched map[*Session]bool
	after   []func()
	pending []told
	told    uint64 // the highest version of an item told so far

	amu    sync.Mutex
	unsent map[int]uint64 // Session.Append's items off the loop whose events are not told: the version before each
	nextU  int
	loopID atomic.Uint64 // the goroutine that runs the loop's tasks, for onLoop

	mu       sync.Mutex
	queue    []task
	wake     chan struct{}
	sessions []*Session
	subs     map[int]*sub
	nextSub  int
	closed   bool
	stopped  chan struct{}
	shut     sync.Once
	shutErr  error
}

// task is one thing for the loop to do. A quick task appends nothing, so it
// needs no record group: a piece of a reply, or of a program's output.
type task struct {
	f     func()
	quick bool
	done  chan struct{} // closed when it is over, group and all
}

// sub is one subscriber: its events wait in a bounded queue.
type sub struct {
	ch   chan Event
	lost bool // the queue overflowed
}

// told is an event to tell, with the version of its item, if it has one,
// and for an item that Session.Append wrote off the loop, its key in unsent.
type told struct {
	e      Event
	v      uint64
	unsent int
}

// subQueue is how many events a subscriber may be behind before it is cut off.
const subQueue = 4096

var (
	errClosed = errors.New("host: closed")
	errOnLoop = errors.New("host: called from the host's loop, such as from a hook; this would wait for itself")
)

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
	if err := checkModules(o.Modules); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(o.File), 0o700); err != nil {
		return nil, err
	}
	_, statErr := os.Stat(o.File)
	// Sync: each step is one group, so one fsync; after a power loss every
	// finished step is in the file, and the next start can open it.
	w, err := trak.OpenWriter(o.File, schema(o.Modules), &trak.Options{Now: o.Now, Sync: true})
	var fe *trak.FormatError
	if errors.As(err, &fe) {
		// Not cut at the damage: what follows it may still be recovered by hand.
		return nil, fmt.Errorf("%s is damaged at byte %d, so it can't be written to: %w. "+
			"Its first part can still be read; move it aside to start a new record", o.File, fe.Offset, err)
	}
	if err != nil {
		return nil, schemaProblem(o.File, o.Modules, err)
	}
	if errors.Is(statErr, fs.ErrNotExist) {
		os.Chmod(o.File, 0o600) // a new record is this user's alone, wherever it is
	}
	h := &Host{o: o, file: w, prefix: o.Prefix, wake: make(chan struct{}, 1), subs: map[int]*sub{}, stopped: make(chan struct{}), unsent: map[int]uint64{}, roots: roots(o.Modules)}
	h.loopID.Store(goid()) // until the loop runs, its tasks run here
	for _, m := range o.Modules {
		h.words = append(h.words, m.Words...)
	}
	if err := h.load(); err != nil {
		w.Close()
		return nil, err
	}
	for _, s := range h.sessions {
		h.run(task{f: s.resume})
	}
	h.loopID.Store(0)
	go h.loop()
	return h, nil
}

// now is the clock in ms since 1970. It never goes back.
func (h *Host) now() int {
	h.base = max(h.base, int(h.o.Now().UnixMilli()))
	return h.base
}

// post runs f on the loop, after what is queued, in a record group of its
// own. It never blocks, so it may be called from the loop itself. It says no
// once the host is closed.
func (h *Host) post(f func()) bool { return h.enqueue(task{f: f}) }

// postQuick is post for a task that appends nothing.
func (h *Host) postQuick(f func()) bool { return h.enqueue(task{f: f, quick: true}) }

func (h *Host) enqueue(t task) bool {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return false
	}
	h.queue = append(h.queue, t)
	h.mu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
	return true
}

// call runs f on the loop and waits until it and its group are over. It
// must not be called from the loop.
func (h *Host) call(f func()) error {
	if h.onLoop() {
		return errOnLoop
	}
	done := make(chan struct{})
	if !h.enqueue(task{f: f, done: done}) {
		return errClosed
	}
	select {
	case <-done:
		return nil
	case <-h.stopped:
		return errClosed
	}
}

func (h *Host) loop() {
	defer close(h.stopped)
	h.loopID.Store(goid())
	timer := time.NewTimer(time.Hour) // one timer, reused: an unstopped time.After lives until it fires
	defer timer.Stop()
	for {
		h.mu.Lock()
		q, closed := h.queue, h.closed
		h.queue = nil
		h.mu.Unlock()
		if closed && len(q) == 0 {
			return
		}
		for _, t := range q {
			h.run(t)
		}
		h.mu.Lock()
		closed = h.closed
		h.mu.Unlock()
		if closed {
			continue // what was posted before the close, and nothing else
		}
		next := 0
		for _, s := range h.sessions {
			if t := s.m.Next(); t != 0 && t <= h.now() && s.err == nil {
				h.run(task{f: s.expire})
			}
			if t := s.m.Next(); t != 0 && s.err == nil && (next == 0 || t < next) {
				next = t
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		var due <-chan time.Time
		if next != 0 {
			timer.Reset(time.Duration(next-h.now()+1) * time.Millisecond)
			due = timer.C
		}
		select {
		case <-h.wake:
		case <-due:
		}
	}
}

// run does one task. What it appends is one trak group, which survives a
// crash whole or not at all; then what it has to tell is told.
func (h *Host) run(t task) {
	if t.quick {
		t.f()
	} else {
		h.touched = map[*Session]bool{}
		ran := false
		err := h.file.Together(func(g *trak.Group) error {
			ran, h.g, h.gerr = true, g, nil
			defer func() { h.g = nil }()
			t.f()
			return h.gerr
		})
		switch {
		case err != nil && !ran:
			// The file takes nothing more: every session stops, as if each
			// had written to it, and the task runs without a group, so that
			// Close and Start still answer. A stopped session records nothing.
			for _, s := range h.sessions {
				s.breakDown(fmt.Errorf("the record could not be written: %w", err))
			}
			t.f()
		case err != nil:
			h.unrecorded(err)
		}
		for s := range h.touched {
			s.new = false
		}
	}
	for len(h.after) > 0 {
		f := h.after[0]
		h.after = h.after[1:]
		f()
	}
	for len(h.pending) > 0 { // an Events hook may append, and so tell more
		events := h.pending
		h.pending = nil
		for _, e := range events {
			h.publish(e)
		}
	}
	if t.done != nil {
		close(t.done)
	}
}

// unrecorded handles a group that could not be written: nothing of it is in
// the file, so the sessions it wrote to no longer match their record and are
// stopped. A session that was being started is dropped.
func (h *Host) unrecorded(err error) {
	h.pending, h.after = nil, nil
	for s := range h.touched {
		if s.new {
			h.mu.Lock()
			h.sessions = h.sessions[:s.n-1]
			h.mu.Unlock()
			continue
		}
		s.breakDown(fmt.Errorf("the record could not be written: %w", err))
	}
}

// append records one item, in the task's group, and tells of it once the
// group is written. e names the session, the list and the numbers to tell.
func (h *Host) append(e Event, v any) string {
	if e.Session > len(h.sessions) || h.sessions[e.Session-1].err != nil {
		return "" // not recorded yet; or closed or broken: its record must stay as its kernel last saw it
	}
	list := fmt.Sprintf("sessions.%d.%s", e.Session-1, e.Kind)
	if h.g == nil { // a quick task should not append; if one does, it goes alone
		a, err := h.file.Append(list, v)
		if err != nil {
			h.logf("can't record %s: %v", list, err)
			return ""
		}
		e.Path = a.Path
		h.pending = append(h.pending, told{e: e, v: a.Version})
		return a.Path
	}
	h.touched[h.sessions[e.Session-1]] = true
	a, err := h.g.Append(list, v)
	if err != nil {
		if h.gerr == nil {
			h.gerr = fmt.Errorf("%s: %w", list, err)
		}
		return ""
	}
	e.Path = a.Path
	h.pending = append(h.pending, told{e: e, v: a.Version})
	return a.Path
}

// emit tells of an event once the task is over. On the loop only.
func (h *Host) emit(e Event) { h.pending = append(h.pending, told{e: e}) }

// onLoop is whether the caller runs on the loop, as a hook does.
func (h *Host) onLoop() bool { return h.loopID.Load() == goid() }

// goid is the calling goroutine's number, from the first line of its stack.
func goid() uint64 {
	var b [64]byte
	f := strings.Fields(string(b[:runtime.Stack(b[:], false)])) // "goroutine 7 [running]:"
	n, _ := strconv.ParseUint(f[1], 10, 64)
	return n
}

// ErrSpec is what Start's error wraps when Options.Spec failed for the new
// session: a setting to fix, such as a model that isn't there, not a fault
// of the host. Nothing is recorded then.
var ErrSpec = errors.New("host: the new session's spec failed")

// Start makes a new session.
func (h *Host) Start(name string) (*Session, error) {
	var s *Session
	var err error
	cerr := h.call(func() {
		if h.g == nil {
			err = errors.New("host: the record takes nothing more")
			return
		}
		s = newSession(h, len(h.sessions)+1)
		if err = s.configure(); err != nil {
			err = fmt.Errorf("%w: %w", ErrSpec, err)
			return
		}
		s.new = true
		h.mu.Lock()
		h.sessions = append(h.sessions, s)
		h.mu.Unlock()
		h.touched[s] = true
		if _, aerr := h.g.Append("sessions", map[string]any{}); aerr != nil {
			h.gerr = aerr
			return
		}
		s.rename(name)
		s.setState()
	})
	switch {
	case cerr != nil:
		return nil, cerr
	case err != nil:
		return nil, err
	case h.Session(s.n) != s:
		return nil, errors.New("host: the new session could not be recorded")
	}
	return s, nil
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

// File is the record, for reading. A module appends through Session.Append,
// or for a root list of its own through Host.Append.
func (h *Host) File() *trak.Writer { return h.file }

// Subscribe calls fn after each event, on a goroutine of its own and in
// order. Events wait for fn in a queue of 4096. A subscriber that falls that
// far behind is cut off: fn gets one last event of kind "lost" and no more,
// and can subscribe again and read the record for what it missed.
func (h *Host) Subscribe(fn func(Event)) (cancel func()) {
	sb := &sub{ch: make(chan Event, subQueue)}
	h.mu.Lock()
	id := h.nextSub
	h.nextSub++
	if h.closed {
		close(sb.ch)
	} else {
		h.subs[id] = sb
	}
	h.mu.Unlock()
	go func() {
		for e := range sb.ch {
			fn(e)
		}
		if sb.lost {
			fn(Event{Kind: "lost"})
		}
	}()
	return func() {
		h.mu.Lock()
		if h.subs[id] == sb {
			delete(h.subs, id)
			close(sb.ch)
		}
		h.mu.Unlock()
	}
}

// publish tells the modules, on the loop, and queues the event for each
// subscriber. Its Version is the highest told, but below every item that
// Session.Append wrote and whose event is still on its way.
func (h *Host) publish(t told) {
	e := t.e
	h.amu.Lock()
	delete(h.unsent, t.unsent)
	h.told = max(h.told, t.v)
	e.Version = h.told
	for _, floor := range h.unsent {
		e.Version = min(e.Version, floor)
	}
	h.amu.Unlock()
	for _, m := range h.o.Modules {
		if m.Events != nil {
			m.Events(e)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, sb := range h.subs {
		select {
		case sb.ch <- e:
		default:
			sb.lost = true
			delete(h.subs, id)
			close(sb.ch)
		}
	}
}

// Close ends what runs and closes the file. The record says what was running,
// so the next Open reports it as over. Kills and the runners' Close run off
// the loop, and Close waits for them at most for the sessions' Kill limit.
func (h *Host) Close() error {
	if h.onLoop() {
		return errOnLoop
	}
	h.shut.Do(func() {
		var stops []func()
		wait := Limits{}.Defaults().Kill
		h.call(func() {
			for _, s := range h.sessions {
				stops = append(stops, s.shutDown()...)
				wait = max(wait, s.lim.Kill)
			}
			h.mu.Lock()
			h.closed = true
			h.mu.Unlock()
		})
		<-h.stopped
		var wg sync.WaitGroup
		for _, stop := range stops {
			wg.Add(1)
			go func() { defer wg.Done(); stop() }()
		}
		over := make(chan struct{})
		go func() { wg.Wait(); close(over) }()
		select {
		case <-over:
		case <-time.After(wait):
			h.logf("some programs or runners did not end within %v", wait)
		}
		h.mu.Lock()
		for id, sb := range h.subs {
			delete(h.subs, id)
			close(sb.ch)
		}
		h.mu.Unlock()
		// A program may be starting still, off the loop (it is killed once its
		// start sees the host closed). Its child, forked and not yet exec'd,
		// holds a copy of the record's file, and so its lock: the record
		// could not be opened again at once. A fork holds ForkLock until its
		// child has exec'd, so the file closes after any such fork, and none
		// copies it meanwhile. Unlike waiting for the start, this never waits
		// for a runner that hangs.
		syscall.ForkLock.RLock()
		h.shutErr = h.file.Close()
		syscall.ForkLock.RUnlock()
	})
	return h.shutErr
}

func (h *Host) logf(format string, args ...any) { h.o.Logf(format, args...) }
