package history

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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
	// More, the last row's, so a page that follows skips nothing. A search
	// with before= and More gives the first row's: the next ?before=.
	Version uint64 `json:"version"`
	// More: rows after these were left out by limit; in a search with
	// before=, older matches. Such a search counts no further: its Total
	// is its rows.
	More    bool     `json:"more"`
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
//	q=TEXT               only items whose text holds TEXT, in any case of a
//	                     to z, or for a program its file, how it ended or
//	                     its output's head or tail; with offset and limit
//	                     it counts them all, with before=V instead it gives
//	                     the newest limit matches before version V (0: of
//	                     all) and reads no further back than it needs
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
		var p *Page
		var err error
		switch get := r.URL.Query().Get; {
		case r.Method != http.MethodGet:
			err = errMethod
		case r.URL.Query().Has("text"):
			err = text(w, o.File(), get)
		default:
			if p, err = serve(r.Context(), o.File(), get, gate); err == nil {
				json.NewEncoder(w).Encode(p)
			}
		}
		code := http.StatusInternalServerError
		switch {
		case err == nil:
			return
		case errors.Is(err, errNoSession):
			code = http.StatusNotFound
		case errors.Is(err, errAsk):
			code = http.StatusBadRequest
		case errors.Is(err, errMethod):
			code = http.StatusMethodNotAllowed
		case errors.Is(err, errBusy):
			w.Header().Set("Retry-After", "2")
			code = http.StatusServiceUnavailable
		}
		w.WriteHeader(code) // {"error": ...}, as web's
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
	})
}

var (
	errAsk    = errors.New("bad request")
	errMethod = errors.New("GET only")
	errBusy   = errors.New("too many requests wait for the record; try again")
)

// text answers text=KIND with the command's lines, as they are read. Nothing
// found is an empty answer.
func text(w http.ResponseWriter, f *trak.File, get func(string) string) error {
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
	if err = errors.Join(err, nerr); err != nil {
		return fmt.Errorf("%w: %v", errAsk, err)
	}
	if _, err := open(f, n); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	b := bufio.NewWriterSize(w, 16<<10)
	if _, err := write(f, n, q, b); err != nil {
		fmt.Fprintf(b, "history: %v\n", err)
	}
	b.Flush() // a client gone is no error to answer
	return nil
}

// ask is a request's numbers.
type ask struct {
	session, turn               int
	offset, after, before, wait int64
	limit                       uint64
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
	a.offset, a.after, a.before = min(max(num("offset", 0), -1<<53), 1<<53), num("after", -1), num("before", -1)
	a.wait, a.limit = min(max(num("wait", 0), 0), 60), uint64(min(max(num("limit", 100), 1), 1000))
	switch {
	case err != nil:
	case get("q") != "" && (a.turn != 0 || a.after >= 0):
		err = fmt.Errorf("%w: q goes with offset and limit, or before, only", errAsk)
	case a.before >= 0 && (get("q") == "" || get("offset") != ""):
		err = fmt.Errorf("%w: before goes with q and limit only", errAsk)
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
	for waited := false; ; {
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
			err = s.search(ctx, f, p, names, q, a)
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
			name = views("agent", s)[0]
		}
		switch {
		case !slices.Contains([]string{"inbox", "messages", "replies", "programs"}, name):
			return nil, fmt.Errorf("%w: unknown list %q", errAsk, name)
		case s.lists[name] != nil && !slices.Contains(names, name): // messages is missing without messaging
			names = append(names, name)
		}
	}
	return names, nil
}

// page answers without q: the rows to start at come from the index, so any
// page costs about the same.
func (s *session) page(p *Page, names []string, a ask) (err error) {
	rows := make([]uint64, len(names))
	for _, name := range names {
		p.Total += s.lists[name].Len()
	}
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
	var cs []*cursor
	for i, name := range names {
		p.Offset += rows[i]
		// One row more than the page, to learn whether there is more.
		cs = append(cs, &cursor{s: s, list: name, row: rows[i], hi: min(s.lists[name].Len(), rows[i]+a.limit+1)})
	}
	err = s.merge(cs, func(it item) (bool, error) {
		if p.More = uint64(len(p.Rows)) == a.limit; !p.More {
			p.Rows = append(p.Rows, row(it))
		}
		return !p.More, nil
	})
	if p.More {
		p.Version = p.Rows[len(p.Rows)-1].Cells.Version
	}
	return err
}

// search answers with q, from trak's Search of the session's appends,
// newest first, which reads the file in large pieces and parses only those
// that hold the text. A hit is in an item's own append, so its version is
// the item's, or in a program's file or end, appended later; then the
// program's version is read. Matches newer than the hit being read are all
// known, so with before= the search stops once limit and one more are.
func (s *session) search(ctx context.Context, f *trak.File, p *Page, names []string, q string, a ask) error {
	type match struct {
		list         string
		row, version uint64
	}
	var all []match
	seen := map[string]bool{}
	before := uint64(a.before)
	if a.before <= 0 {
		before = math.MaxUint64
	}
	settled := func(v uint64) (n uint64) { // the matches above v
		for _, m := range all {
			if m.version > v {
				n++
			}
		}
		return n
	}
	var err error
	query := trak.Query{Text: q, Fold: true, Under: s.at, Before: s.v.Version() + 1}
	serr := f.Search(ctx, query, func(h trak.Hit) bool {
		list, rest, _ := strings.Cut(strings.TrimPrefix(h.Leaf, s.at+"."), ".")
		number, field, _ := strings.Cut(rest, ".")
		row, perr := strconv.ParseUint(number, 10, 64)
		at := s.at + "." + list + "." + number
		own := h.Path == at && (field == "" || field == "text")
		output := list == "programs" && (strings.HasPrefix(field, "output.") ||
			strings.HasPrefix(field, "end.") && slices.Contains([]string{"how", "head", "tail"}, field[strings.LastIndex(field, ".")+1:]))
		if perr == nil && (own || output) && slices.Contains(names, list) && !seen[at] {
			seen[at] = true
			m := match{list, row, h.Version}
			if !own {
				m.version, err = version(s.lists[list], row)
			}
			if m.version < before {
				all = append(all, m)
			}
		}
		return err == nil && !(a.before >= 0 && uint64(len(all)) > a.limit && settled(h.Version) > a.limit)
	})
	if err = errors.Join(err, serr); err != nil {
		return err
	}
	slices.SortFunc(all, func(x, y match) int { return cmp.Compare(x.version, y.version) })
	p.Total = uint64(len(all))
	if a.before >= 0 { // the newest limit, and whether there are more
		p.More = p.Total > a.limit
		all = all[p.Total-min(p.Total, a.limit):]
		p.Total = uint64(len(all))
	} else {
		if a.offset < 0 {
			a.offset = max(int64(p.Total)+a.offset, 0)
		}
		p.Offset = min(uint64(a.offset), p.Total)
		p.More = p.Offset+a.limit < p.Total
		all = all[p.Offset:min(p.Offset+a.limit, p.Total)]
	}
	var cs []*cursor
	for _, m := range all {
		cs = append(cs, &cursor{s: s, list: m.list, row: m.row, hi: m.row + 1})
	}
	err = s.merge(cs, func(it item) (bool, error) {
		p.Rows = append(p.Rows, row(it))
		return true, nil
	})
	if a.before >= 0 && p.More {
		p.Version = p.Rows[0].Cells.Version
	}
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
