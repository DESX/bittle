package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/desx/bittle/host"
)

const (
	ring  = 4096 // events kept for a stream that comes back with Last-Event-ID
	queue = 1024 // events a stream may be behind before it is cut off
	cut   = 4096 // bytes of an event's text that go out
)

// hub is web's one subscription to the host. It numbers the events, keeps
// the last of them for streams that resume, and hands them to the streams.
// Its ids are "epoch-seq-version": the epoch is new for each subscription,
// so an id from before a restart, or from before the host cut web off, can't
// resume; the version is the event's Event.Version, which a stream that
// can't resume gives back in its hello, for reading the record after it.
type hub struct {
	w      *Web
	mu     sync.Mutex
	epoch  string
	seq    uint64
	kept   []item // the last events, oldest first
	conns  map[*conn]bool
	cancel func()
	closed bool
}

type item struct {
	seq  uint64
	e    host.Event
	data []byte // the event as the stream sends it
}

// conn is one listener: an event stream, or an output stream that waits for
// its program's end. cut closes when it fell behind or the hub stopped.
type conn struct {
	ch   chan item
	cut  chan struct{}
	once sync.Once
}

func (c *conn) stop() { c.once.Do(func() { close(c.cut) }) }

func (h *hub) start(w *Web) {
	h.w, h.conns = w, map[*conn]bool{}
	h.subscribe()
}

// subscribe begins a new epoch. h.mu is held, or the hub is new.
func (h *hub) subscribe() {
	h.epoch, h.seq, h.kept = strconv.FormatInt(time.Now().UnixNano(), 36), 0, nil
	h.cancel = h.w.h.Subscribe(h.event)
}

// event takes one of the host's events, on the subscription's goroutine.
func (h *hub) event(e host.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	if e.Kind == "lost" { // web fell behind: every stream starts over
		h.cancel()
		for c := range h.conns {
			c.stop()
		}
		h.w.mu.Lock()
		clear(h.w.meta) // read again from the record and the host
		h.w.mu.Unlock()
		h.subscribe()
		return
	}
	h.w.track(e)
	if e.Kind == "output" { // a UI follows output through its own endpoint
		return
	}
	if len(e.Text) > cut {
		e.Text = strings.ToValidUTF8(e.Text[:cut], "") + "…"
	}
	h.seq++
	data, _ := json.Marshal(struct {
		Session int    `json:"session"`
		Kind    string `json:"kind"`
		Path    string `json:"path,omitempty"`
		Text    string `json:"text,omitempty"`
		Program int    `json:"program,omitempty"`
		Prompt  int    `json:"prompt,omitempty"`
		Version uint64 `json:"version"`
	}{e.Session, e.Kind, e.Path, e.Text, e.Program, e.Prompt, e.Version})
	it := item{h.seq, e, []byte(fmt.Sprintf("id: %s-%d-%d\ndata: %s\n\n", h.epoch, h.seq, e.Version, data))}
	if len(h.kept) == ring {
		h.kept = h.kept[1:]
	}
	h.kept = append(h.kept, it)
	for c := range h.conns {
		select {
		case c.ch <- it:
		default:
			c.stop() // it comes back with its Last-Event-ID
		}
	}
}

// track keeps the status of a session up to date, and notes each program's
// output file. Only a job counts as running: a watchdog or monitor program
// is the host's look at it.
func (w *Web) track(e host.Event) {
	s := w.h.Session(e.Session)
	if s == nil {
		return
	}
	job := false
	switch e.Kind {
	case "programs":
		kind, _ := w.h.File().Latest().Text(e.Path + ".kind")
		job = kind == "job"
	case "output", fmt.Sprintf("programs.%d.output", e.Program-1):
		w.queue(s, e.Program, e.Kind == "output")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	m := w.get(s)
	switch {
	case e.Kind == "state":
		m.since = time.Now().UnixMilli()
	case e.Kind == "programs":
		if job && !slices.Contains(m.running, e.Program) { // get may have found it
			m.running = append(m.running, e.Program)
		}
	case strings.HasPrefix(e.Kind, "programs.") && strings.HasSuffix(e.Kind, ".end"):
		for i, p := range m.running {
			if p == e.Program {
				m.running = append(m.running[:i:i], m.running[i+1:]...)
				break
			}
		}
	}
}

// join adds a listener. With the id of the last event a stream had, it also
// gives the events after it, if they are all still kept, and that event's
// version, whether or not it can resume.
func (h *hub) join(last string) (c *conn, missed []item, resumed bool, version uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c = &conn{ch: make(chan item, queue), cut: make(chan struct{})}
	if h.closed {
		c.stop()
		return c, nil, false, 0
	}
	h.conns[c] = true
	epoch, n, _ := strings.Cut(last, "-")
	n, v, _ := strings.Cut(n, "-")
	version, _ = strconv.ParseUint(v, 10, 64)
	seq, err := strconv.ParseUint(n, 10, 64)
	if err != nil || epoch != h.epoch || seq > h.seq {
		return c, nil, false, version
	}
	first := h.seq + 1 - uint64(len(h.kept)) // the seq of kept[0]
	if seq+1 < first {
		return c, nil, false, version
	}
	return c, append([]item(nil), h.kept[seq+1-first:]...), true, version
}

func (h *hub) leave(c *conn) {
	h.mu.Lock()
	delete(h.conns, c)
	h.mu.Unlock()
}

func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed = true
		h.cancel()
		for c := range h.conns {
			c.stop()
		}
	}
}

// events is the event stream (SSE). It opens with a hello event that says
// whether it resumed after Last-Event-ID, and the version that id holds; if
// it did not resume, the client reads again what it shows, or the record's
// items after that version. A beat event comes every Options.Beat, so a dead connection is
// noticed; the stream ends when it falls behind or the host cut web off,
// and the client comes back.
func (w *Web) events(rw http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(rw)
	hd := rw.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Accel-Buffering", "no")
	c, missed, resumed, version := w.hub.join(r.Header.Get("Last-Event-ID"))
	defer w.hub.leave(c)
	send := func(b []byte) bool {
		rc.SetWriteDeadline(time.Now().Add(2 * w.o.Beat)) // a dead peer ends the stream
		_, err := rw.Write(b)
		return err == nil
	}
	hello := fmt.Sprintf("event: hello\ndata: {\"resumed\":%t,\"beat\":%d,\"version\":%d}\n\n",
		resumed, w.o.Beat.Milliseconds(), version)
	if !send([]byte(hello)) {
		return
	}
	for _, it := range missed {
		if !send(it.data) {
			return
		}
	}
	beat := time.NewTicker(w.o.Beat)
	defer beat.Stop()
	for rc.Flush() == nil {
		var b []byte
		select {
		case it := <-c.ch:
			b = it.data
		case <-beat.C:
			b = []byte("event: beat\ndata: {}\n\n")
		case <-c.cut:
			return
		case <-r.Context().Done():
			return
		}
		if !send(b) {
			return
		}
	}
}
