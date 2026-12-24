package history

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	trak "github.com/desx/trak/go"
)

// Page is the handler's answer: the table widget's shape, with what the
// chat needs besides. Rows are items of the lists asked for, in the file's
// order; Offset is the first one's index among them.
type Page struct {
	Total   uint64   `json:"total"`   // the items of those lists, or with q the matches
	Offset  uint64   `json:"offset"`  // of the first row
	Version uint64   `json:"version"` // of the file as read: the next ?after=
	Turns   int      `json:"turns"`   // prompts so far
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
	Turn    int    `json:"turn"`
	Time    int64  `json:"time"` // ms since 1970
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	Version uint64 `json:"version"`
	Source  string `json:"source,omitempty"`  // inbox
	Use     string `json:"use,omitempty"`     // replies
	Program int    `json:"program,omitempty"` // programs: its number; then its end
	How     string `json:"how,omitempty"`
	Bytes   int64  `json:"bytes,omitempty"`
	File    string `json:"file,omitempty"`
	Output  string `json:"output,omitempty"` // the head and tail the record keeps
}

var columns = []Column{{"turn", "Turn", "num"}, {"time", "Time", "time"}, {"kind", "Kind", ""}, {"text", "Text", ""}}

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
func Handler(f *trak.File) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Query().Has("text") {
			text(w, f, r.URL.Query().Get)
			return
		}
		p, err := serve(r.Context(), f, r.URL.Query().Get)
		switch {
		case errors.Is(err, errNoSession):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, errAsk):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			json.NewEncoder(w).Encode(p)
		}
	})
}

var errAsk = errors.New("bad request")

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
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, err := open(f, n); err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, errNoSession) {
			code = http.StatusNotFound
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	b := bufio.NewWriterSize(w, 16<<10)
	if _, err := Write(f, n, q, b); err != nil {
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
	a.offset, a.after, a.wait = num("offset", 0), num("after", -1), min(max(num("wait", 0), 0), 60)
	a.limit = uint64(min(max(num("limit", 100), 1), 1000))
	if get("q") != "" && (a.turn != 0 || a.after >= 0) && err == nil {
		err = fmt.Errorf("%w: q goes with offset and limit only", errAsk)
	}
	return a, err
}

func serve(ctx context.Context, f *trak.File, get func(string) string) (*Page, error) {
	a, err := parseAsk(get)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(time.Duration(a.wait) * time.Second)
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
		wctx, cancel := context.WithDeadline(ctx, deadline)
		_, err = f.Wait(wctx, s.v.Version())
		cancel()
		if err != nil {
			return p, nil // the wait is over: nothing came
		}
	}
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
		cs = append(cs, &cursor{s: s, t: t, list: name, row: rows[i], hi: min(s.lists[name].Len(), rows[i]+a.limit)})
	}
	return merge(cs, func(it Item) (bool, error) {
		p.Rows = append(p.Rows, row(it))
		return uint64(len(p.Rows)) < a.limit, nil
	})
}

// search answers with q: it reads every item of the lists and counts the
// matches. An offset below 0 keeps a window of the last ones.
func (s *session) search(p *Page, names []string, q string, a ask) error {
	t := &turner{s: s}
	var cs []*cursor
	for _, name := range names {
		cs = append(cs, &cursor{s: s, t: t, list: name, hi: s.lists[name].Len()})
	}
	err := merge(cs, func(it Item) (bool, error) {
		r := row(it)
		if !strings.Contains(strings.ToLower(r.Cells.Text), q) && !strings.Contains(strings.ToLower(r.Cells.Output), q) {
			return true, nil
		}
		p.Total++
		switch {
		case a.offset < 0:
			p.Rows = append(p.Rows, r)
			if int64(len(p.Rows)) > -a.offset {
				p.Rows = p.Rows[1:]
			}
		case p.Total > uint64(a.offset) && uint64(len(p.Rows)) < a.limit:
			p.Rows = append(p.Rows, r)
		}
		return true, nil
	})
	p.Offset = min(uint64(max(a.offset, 0)), p.Total)
	if a.offset < 0 {
		p.Offset = p.Total - uint64(len(p.Rows))
		p.Rows = p.Rows[:min(uint64(len(p.Rows)), a.limit)]
	}
	return err
}

// row is an item as the handler shows it.
func row(it Item) Row {
	c := Cells{Turn: it.Turn, Time: it.Time.UnixMilli(), Text: it.Text, Version: it.Version,
		Source: it.Source, Use: it.Use, Program: it.Program, File: it.File}
	switch it.List {
	case "inbox":
		c.Kind = "post"
		if it.Source == "user" {
			c.Kind = "user"
		}
	case "messages":
		c.Kind = "agent"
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
