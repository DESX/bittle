package history

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	trak "github.com/desx/trak/go"
)

// Page is the handler's answer: the table widget's shape, with what the
// chat needs besides. Rows are items of the lists asked for, in the file's
// order; Offset is the first one's index among them.
type Page struct {
	Total  uint64 `json:"total"`  // the items of those lists, or with q the matches
	Offset uint64 `json:"offset"` // of the first row
	// Version is the next ?after=: the file's version as read, or, when
	// More, the last row's, so a page that follows skips nothing.
	Version uint64   `json:"version"`
	More    bool     `json:"more"`  // rows after these were left out by limit
	Turns   int      `json:"turns"` // prompts so far
	Columns []Column `json:"columns"`
	Rows    []Row    `json:"rows"`
}

// Column is one of the table's columns.
type Column struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Kind  string `json:"kind,omitempty"`
}

// Row is one item.
type Row struct {
	ID    string `json:"id"` // its record path
	Cells Cells  `json:"cells"`
}

// Cells are an item's values. Kind is user or post (inbox), agent
// (messages), reply or compaction (replies), script, watchdog or monitor
// (programs).
type Cells struct {
	Turn     int    `json:"turn"`
	Time     int64  `json:"time"` // ms since 1970
	Kind     string `json:"kind"`
	Text     string `json:"text"`
	Version  uint64 `json:"version"`
	Source   string `json:"source,omitempty"`   // inbox
	Use      string `json:"use,omitempty"`      // replies
	Message  string `json:"message,omitempty"`  // messages: messaging's kind, start, chat, done or blocked
	Watchdog bool   `json:"watchdog,omitempty"` // messages: from a watchdog program
	Program  int    `json:"program,omitempty"`  // programs: its number, then its end; messages: the program it came from
	How      string `json:"how,omitempty"`
	Bytes    int64  `json:"bytes,omitempty"`
	File     string `json:"file,omitempty"`
	Output   string `json:"output,omitempty"` // the head and tail the record keeps
}

var columns = []Column{{"turn", "Turn", "num"}, {"time", "Time", "time"}, {"kind", "Kind", ""}, {"text", "Text", ""}}

// Handler serves pages of a session's items of f, for the table and the
// chat, with Options' defaults: Options{File: ...}.Handler() is the same.
func Handler(f *trak.File) http.Handler {
	return Options{File: func() *trak.File { return f }}.Handler()
}

// Handler serves pages of a session's items, for the table and the chat.
// The application mounts it behind guard. GET with:
//
//	session=N            the session, from 1 (needed)
//	lists=L,...          of inbox, messages, replies, programs, and agent:
//	                     messages, or replies without messaging; default inbox,agent
//	offset=O, limit=L    the page: O from 0, or below 0 from the end; L 1 to 1000, 100
//	turn=T               the page from the first item of turn T on
//	after=V              the items after version V, as they come; wait=S
//	                     waits up to S seconds (60 at most) for one
//	q=TEXT               only items whose text or output holds TEXT, in
//	                     any case, with offset and limit: it reads them all
//	text=KIND            plain text instead, as `history KIND` prints it,
//	                     with last=N, range=A:B, grep=TEXT and full=1
//
// An error is {"error": ...}. Past Options.Waiters requests that wait at
// once, one that would wait gets 503, with Retry-After.
func (o Options) Handler() http.Handler {
	waiters := int64(o.Waiters)
	if waiters <= 0 {
		waiters = 64
	}
	var waiting atomic.Int64
	gate := func() (release func(), ok bool) {
		if waiting.Add(1) > waiters {
			waiting.Add(-1)
			return nil, false
		}
		return func() { waiting.Add(-1) }, true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet {
			fail(w, http.StatusMethodNotAllowed, errors.New("GET only"))
			return
		}
		if r.URL.Query().Has("text") {
			text(w, o.File(), r.URL.Query().Get)
			return
		}
		p, err := serve(r.Context(), o.File(), r.URL.Query().Get, gate)
		switch {
		case errors.Is(err, errNoSession):
			fail(w, http.StatusNotFound, err)
		case errors.Is(err, errAsk):
			fail(w, http.StatusBadRequest, err)
		case errors.Is(err, errBusy):
			w.Header().Set("Retry-After", "2")
			fail(w, http.StatusServiceUnavailable, err)
		case err != nil:
			fail(w, http.StatusInternalServerError, err)
		default:
			json.NewEncoder(w).Encode(p)
		}
	})
}

// fail answers {"error": ...}, as web does.
func fail(w http.ResponseWriter, code int, err error) {
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

var (
	errAsk  = errors.New("bad request")
	errBusy = errors.New("too many requests wait for the record; try again")
)

// text answers text=KIND with the command's lines, as they are read. Nothing
// found is an empty answer.
func text(w http.ResponseWriter, f *trak.File, get func(string) string) {
	args := []string{get("text")}
	for _, flag := range []string{"last", "range", "grep"} {
		if v := get(flag); v != "" {
			args = append(args, "--"+flag+"="+v)
		}
	}
	if get("full") == "1" {
		args = append(args, "--full")
	}
	q, _, err := parse(args)
	n, nerr := strconv.Atoi(get("session"))
	if err == nil && nerr != nil {
		err = errors.New("session is not a number")
	}
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	if _, err := open(f, n); err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, errNoSession) {
			code = http.StatusNotFound
		}
		fail(w, code, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	b := bufio.NewWriterSize(w, 16<<10)
	if _, err := write(f, n, q, b); err != nil {
		fmt.Fprintf(b, "history: %v\n", err)
	}
	b.Flush()
}

// ask is a request's numbers.
type ask struct {
	session, turn       int
	offset, after, wait int64
	limit               uint64
}

func parseAsk(get func(string) string) (a ask, err error) {
	num := func(name string, def int64) int64 {
		if get(name) == "" || err != nil {
			return def
		}
		n, perr := strconv.ParseInt(get(name), 10, 64)
		if perr != nil {
			err = fmt.Errorf("%w: %s is not a number", errAsk, name)
		}
		return n
	}
	a.session, a.turn = int(num("session", 0)), int(num("turn", 0))
	a.offset, a.after, a.wait = min(max(num("offset", 0), -1<<53), 1<<53), num("after", -1), min(max(num("wait", 0), 0), 60)
	a.limit = uint64(min(max(num("limit", 100), 1), 1000))
	if get("q") != "" && (a.turn != 0 || a.after >= 0) && err == nil {
		err = fmt.Errorf("%w: q goes with offset and limit only", errAsk)
	}
	return a, err
}

// serve answers one request. A request that waits for the record (after=
// with wait=) takes a place from gate first, and reads its page again only
// when the session's lists it asked for grew.
func serve(ctx context.Context, f *trak.File, get func(string) string, gate func() (func(), bool)) (*Page, error) {
	a, err := parseAsk(get)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(time.Duration(a.wait) * time.Second)
	waited := false
	for {
		s, err := open(f, a.session)
		if err != nil {
			return nil, err
		}
		s.ends = true
		names, err := chosen(s, get("lists"))
		if err != nil {
			return nil, err
		}
		p := &Page{Version: s.v.Version(), Turns: s.turns(), Columns: columns, Rows: []Row{}}
		if q := get("q"); q != "" {
			err = s.search(p, names, strings.ToLower(q), a)
		} else {
			err = s.page(p, names, a)
		}
		if err != nil || a.after < 0 || len(p.Rows) > 0 || !time.Now().Before(deadline) {
			return p, err
		}
		if !waited {
			release, ok := gate()
			if !ok {
				return nil, errBusy
			}
			defer release()
			waited = true
		}
		lens := s.lens(names)
		wctx, cancel := context.WithDeadline(ctx, deadline)
		for v := s.v.Version(); err == nil; {
			if v, err = f.Wait(wctx, v); err == nil {
				if now, oerr := open(f, a.session); oerr != nil || !slices.Equal(now.lens(names), lens) {
					break // the session's lists grew: read the page again
				}
			}
		}
		cancel()
		if err != nil {
			return p, nil // the wait is over: nothing came
		}
	}
}

// lens are the lengths of the named lists.
func (s *session) lens(names []string) []uint64 {
	var out []uint64
	for _, name := range names {
		out = append(out, s.lists[name].Len())
	}
	return out
}

// chosen reads lists=, without repeats.
func chosen(s *session, ask string) ([]string, error) {
	if ask == "" {
		ask = "inbox,agent"
	}
	var names []string
	for _, name := range strings.Split(ask, ",") {
		if name == "agent" {
			name = "replies"
			if s.lists["messages"] != nil {
				name = "messages"
			}
		}
		if _, known := map[string]bool{"inbox": true, "messages": true, "replies": true, "programs": true}[name]; !known {
			return nil, fmt.Errorf("%w: unknown list %q", errAsk, name)
		}
		if s.lists[name] == nil {
			continue // messaging's, in a host without it
		}
		dup := false
		for _, n := range names {
			dup = dup || n == name
		}
		if !dup {
			names = append(names, name)
		}
	}
	return names, nil
}

// page answers without q: the rows to start at come from the index, so any
// page costs about the same.
func (s *session) page(p *Page, names []string, a ask) error {
	rows := make([]uint64, len(names))
	for _, name := range names {
		p.Total += s.lists[name].Len()
	}
	var err error
	for i, name := range names {
		switch {
		case err != nil:
		case a.after >= 0:
			rows[i], err = s.after(s.lists[name], uint64(a.after))
		case a.turn > 0:
			rows[i], err = s.start(name, a.turn)
		}
	}
	if a.after < 0 && a.turn <= 0 && err == nil {
		if a.offset < 0 {
			a.offset = max(int64(p.Total)+a.offset, 0)
		}
		rows, err = s.locate(names, uint64(a.offset))
	}
	if err != nil {
		return err
	}
	t := &turner{s: s}
	var cs []*cursor
	for i, name := range names {
		p.Offset += rows[i]
		// One row more than the page, to learn whether there is more.
		cs = append(cs, &cursor{s: s, t: t, list: name, row: rows[i], hi: min(s.lists[name].Len(), rows[i]+a.limit+1)})
	}
	err = merge(cs, func(it item) (bool, error) {
		if uint64(len(p.Rows)) == a.limit {
			p.More = true
			return false, nil
		}
		p.Rows = append(p.Rows, row(it))
		return true, nil
	})
	if p.More {
		p.Version = p.Rows[len(p.Rows)-1].Cells.Version
	}
	return err
}

// search answers with q: it reads every item of the lists and counts the
// matches. An offset below 0, -K, is the page from K matches before the
// end: a ring of K rows when K is at most the limit, else a first read
// that counts them.
func (s *session) search(p *Page, names []string, q string, a ask) error {
	match := func(fn func(Row)) error {
		t := &turner{s: s}
		var cs []*cursor
		for _, name := range names {
			cs = append(cs, &cursor{s: s, t: t, list: name, hi: s.lists[name].Len()})
		}
		return merge(cs, func(it item) (bool, error) {
			if r := row(it); strings.Contains(strings.ToLower(r.Cells.Text), q) || strings.Contains(strings.ToLower(r.Cells.Output), q) {
				fn(r)
			}
			return true, nil
		})
	}
	if k := uint64(-a.offset); a.offset < 0 && k <= a.limit {
		ring := make([]Row, 0, k)
		err := match(func(r Row) {
			if uint64(len(ring)) < k {
				ring = append(ring, r)
			} else {
				ring[p.Total%k] = r
			}
			p.Total++
		})
		if at := int(p.Total % k); uint64(len(ring)) == k {
			p.Rows = append(ring[at:], ring[:at]...)
		} else {
			p.Rows = ring
		}
		p.Offset = p.Total - uint64(len(p.Rows))
		return err
	}
	if a.offset < 0 {
		var total int64
		if err := match(func(Row) { total++ }); err != nil {
			return err
		}
		a.offset = max(total+a.offset, 0)
	}
	err := match(func(r Row) {
		if p.Total++; p.Total > uint64(a.offset) && uint64(len(p.Rows)) < a.limit {
			p.Rows = append(p.Rows, r)
		}
	})
	p.Offset = min(uint64(a.offset), p.Total)
	p.More = p.Offset+uint64(len(p.Rows)) < p.Total
	return err
}

// row is an item as the handler shows it.
func row(it item) Row {
	c := Cells{Turn: it.Turn, Time: it.Time.UnixMilli(), Text: it.Text, Version: it.Version,
		Source: it.Source, Use: it.Use, Program: it.Program, File: it.File}
	switch it.List {
	case "inbox":
		c.Kind = "post"
		if it.Source == "user" {
			c.Kind = "user"
		}
	case "messages":
		c.Kind, c.Message, c.Watchdog = "agent", it.Kind, it.Watchdog
	case "replies":
		c.Kind = "reply"
		if it.Use == "notes" {
			c.Kind = "compaction"
		}
	case "programs":
		c.Kind = map[string]string{"job": "script"}[it.Kind]
		if c.Kind == "" {
			c.Kind = it.Kind
		}
		if it.End != nil {
			c.How, c.Bytes = it.End.How, it.End.Bytes
		}
		c.Output = output(it)
	}
	return Row{ID: it.ID, Cells: c}
}
