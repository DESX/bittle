package bittle

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle/internal/store"
)

// A view is a table over a trak list. Rows are made when they are asked for,
// so a page of a list of a million costs as much as a page of ten.

// Column describes one column of a view.
type Column struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Kind     string   `json:"kind"` // text, num, bytes, time, duration, enum, state, tokens
	Editable bool     `json:"editable,omitempty"`
	Hidden   bool     `json:"hidden,omitempty"` // not shown until chosen
	Words    []string `json:"words,omitempty"`
	Desc     string   `json:"desc,omitempty"`
	Width    int      `json:"width,omitempty"`
}

// Row is one row. N is its position in the view.
type Row struct {
	Key   string         `json:"key"`
	N     int            `json:"n"`
	Cells map[string]any `json:"cells"`
}

// Query asks for a page of a view.
type Query struct {
	V      uint64            // as of this version; 0: now
	Params map[string]string // what the view is about, such as session
	Sort   string            // a column, with a leading - for descending
	Text   string            // rows that contain this
	Filter map[string]string // rows whose column matches
	From   int               // the first row; below 0 it counts back from the end
	N      int               // how many rows; default 50, at most 1000
}

// Page is the answer.
type Page struct {
	V        uint64   `json:"v"`
	Total    int      `json:"total"`
	From     int      `json:"from"`
	Scanning float64  `json:"scanning"` // the share of the list looked at; 1: all
	Columns  []Column `json:"columns"`
	Rows     []Row    `json:"rows"`
}

// viewDef makes rows out of the items of one list.
type viewDef struct {
	list    string // path
	all     bool   // removed items too
	columns []Column
	keep    func(item any) bool // nil: every item
	row     func(m uint64, item any) (key string, cells map[string]any)
	text    func(item any, has func(text string) bool) bool // searches beyond the cells
	grows   bool                                            // items hardly change once newer ones follow
}

var errNoView = errors.New("no such view")

func (e *Engine) view(name string, view *trak.View, now bool, p map[string]string) (*viewDef, error) {
	session := func() (string, error) {
		id := p["session"]
		n, err := e.sessionNumber(id)
		if err != nil {
			return "", err
		}
		return "sessions." + strconv.Itoa(n), nil
	}
	switch name {
	case "sessions":
		d := &viewDef{list: "sessions", all: p["all"] != "", columns: sessionColumns, row: func(_ uint64, item any) (string, map[string]any) {
			return e.sessionRow(item.(*trak.Object))
		}}
		if folder := cleanPath(p["under"]); folder != "" {
			d.keep = func(item any) bool { return under(store.Text(item.(*trak.Object), "path"), folder) }
		}
		return d, nil
	case "turns":
		path, err := session()
		if err != nil {
			return nil, err
		}
		var s *liveCopy
		if now {
			s = e.liveSide(path)
		}
		return &viewDef{list: path + ".turns", columns: turnColumns, grows: true,
			row: func(m uint64, item any) (string, map[string]any) {
				return turnRow(pathID(path), m, item.(*trak.Object), view, path, s)
			},
			text: func(item any, has func(string) bool) bool {
				o := item.(*trak.Object)
				if has(store.Text(o, "prompt")) || has(store.Text(o, "message")) || has(chatOf(o, 1<<30)) {
					return true
				}
				return has(store.Text(store.Last(o, "reply"), "text")) || has(store.Text(store.Last(o, "exit"), "output"))
			}}, nil
	case "tasks":
		path, err := session()
		if err != nil {
			return nil, err
		}
		return &viewDef{list: path + ".tasks", columns: taskColumns, row: func(m uint64, item any) (string, map[string]any) {
			o := item.(*trak.Object)
			v, st := store.Values(o), store.LastValues(o, "status")
			return fmt.Sprintf("%s.%d", pathID(path), m), map[string]any{"title": v["title"], "status": st["state"], "text": st["text"],
				"doc": v["document"], "audit": pathID(st["audit"]), "started": store.Created(o).UnixMilli()}
		}}, nil
	case "backends":
		return listView(view, "backends")
	case "logins":
		return listView(view, "logins")
	case "list":
		return listView(view, p["path"])
	}
	return nil, errNoView
}

// View returns a page of a view.
func (e *Engine) View(name string, q Query) (*Page, error) {
	view, err := e.at(q.V)
	if err != nil {
		return nil, err
	}
	if q.N <= 0 {
		q.N = 50
	}
	q.N = min(q.N, 1000)
	if name == "status" {
		return e.statusPage(view, q)
	}
	d, err := e.view(name, view, q.V == 0, q.Params)
	if err != nil {
		return nil, err
	}
	page := &Page{V: view.Version(), Scanning: 1, Columns: d.columns, Rows: []Row{}}
	l := store.List(view, d.list)
	if l == nil {
		return nil, fmt.Errorf("there is no list %s", d.list)
	}
	clamp := func(total int) {
		page.Total = total
		if q.From < 0 {
			q.From += total
		}
		page.From = max(0, min(q.From, total))
	}
	if d.keep == nil && q.Sort == "" && q.Text == "" && len(q.Filter) == 0 {
		total, visit := l.Len(), l.Range
		if d.all {
			total, visit = l.Count(), l.RangeAll
		}
		clamp(int(total))
		at := page.From
		err := visit(uint64(at), uint64(at+q.N), func(m uint64, item any) error {
			key, cells := d.row(m, item)
			page.Rows = append(page.Rows, Row{key, at, cells})
			at++
			return nil
		})
		return page, err
	}
	nums, share, err := e.indexes.rows(e, name, q)
	if err != nil {
		return nil, err
	}
	clamp(len(nums))
	page.Scanning = share
	for at := page.From; at < min(len(nums), page.From+q.N); at++ {
		item, err := l.Item(int64(nums[at]))
		if err != nil {
			continue // the index can be a moment newer than this view
		}
		key, cells := d.row(nums[at], item)
		page.Rows = append(page.Rows, Row{key, at, cells})
	}
	return page, nil
}

var sessionColumns = []Column{
	{Name: "id", Label: "Session", Kind: "text", Width: 64},
	{Name: "name", Label: "Name", Kind: "text", Editable: true, Width: 220},
	{Name: "path", Label: "Folder", Kind: "text", Editable: true, Width: 120},
	{Name: "state", Label: "State", Kind: "state", Width: 90},
	{Name: "detail", Label: "Detail", Kind: "text", Width: 200},
	{Name: "active", Label: "Last active", Kind: "time", Width: 130},
	{Name: "turns", Label: "Turns", Kind: "num", Width: 64},
	{Name: "notify", Label: "Notifies", Kind: "text", Desc: "Who hears when it stops: person, or a session", Editable: true, Width: 90},
	{Name: "parent", Label: "Parent", Kind: "text", Width: 64},
	{Name: "created", Label: "Started", Kind: "time", Hidden: true, Width: 130},
	{Name: "backend", Label: "Backend", Kind: "text", Hidden: true, Width: 90},
	{Name: "model", Label: "Model", Kind: "text", Hidden: true, Width: 120},
	{Name: "context", Label: "Run context", Kind: "text", Hidden: true, Width: 120},
	{Name: "folder", Label: "Harness folder", Kind: "text", Hidden: true, Width: 200},
	{Name: "hidden", Label: "Hidden", Kind: "enum", Words: []string{"yes", "no"}, Hidden: true, Width: 64},
	{Name: "pending", Label: "Messages waiting", Kind: "num", Hidden: true, Width: 64},
}

// pendingOf counts messages not yet delivered. Quiet ones don't count: they
// wait for the next prompt, however long that takes.
func pendingOf(o *trak.Object) int {
	l := store.List(o, "inbox")
	if l == nil {
		return 0
	}
	from := uint64(0)
	if last := store.Last(o, "turns"); last != nil {
		from = uint64(store.Num(last, "inbox"))
	}
	n := 0
	for i := from; i < l.Count(); i++ {
		x, err := l.Item(int64(i))
		if m, ok := x.(*trak.Object); err == nil && ok && store.Text(m, "quiet") != "on" {
			n++
		}
	}
	return n
}

func (e *Engine) sessionRow(o *trak.Object) (string, map[string]any) {
	id := pathID(o.Path())
	v := store.Values(o)
	last := store.Last(o, "state")
	st := store.Values(last)
	hidden := "no"
	if o.Removed() {
		hidden = "yes"
	}
	return id, map[string]any{
		"id": id, "name": store.Text(o, "name"), "path": store.Text(o, "path"), "state": st["state"], "detail": st["detail"],
		"active": store.Created(last).UnixMilli(), "turns": store.Len(o, "turns"), "notify": notifyText(store.LastValues(o, "notify")),
		"parent": pathID(v["parent"]), "created": store.Created(o).UnixMilli(), "backend": store.Text(o, "settings.backend"),
		"model": store.Text(o, "settings.model"), "context": store.Text(o, "settings.context"), "folder": v["folder"],
		"hidden": hidden, "pending": pendingOf(o),
	}
}

var turnColumns = []Column{
	{Name: "kind", Label: "Kind", Kind: "state", Width: 80},
	{Name: "state", Label: "State", Kind: "state", Width: 90},
	{Name: "started", Label: "Started", Kind: "time", Width: 130},
	{Name: "summary", Label: "Summary", Kind: "text", Width: 260},
	{Name: "message", Label: "Message", Kind: "text", Width: 260},
	{Name: "chat", Label: "Chat", Kind: "text", Width: 260},
	{Name: "result", Label: "Result", Kind: "text", Width: 200},
	{Name: "received", Label: "Received", Kind: "bytes", Desc: "Bytes from the model", Width: 80},
	{Name: "bash", Label: "Output", Kind: "bytes", Desc: "Bytes printed by bash", Width: 80},
	{Name: "duration", Label: "Ran for", Kind: "duration", Width: 80},
	{Name: "used", Label: "Context", Kind: "tokens", Width: 80},
	{Name: "by", Label: "From", Kind: "enum", Words: []string{"user", "session", "harness"}, Hidden: true, Width: 80},
	{Name: "about", Label: "Checks turn", Kind: "num", Hidden: true, Width: 64},
	{Name: "offset", Label: "After", Kind: "duration", Desc: "Time since the turn it checks started", Hidden: true, Width: 80},
	{Name: "depth", Label: "Indent", Kind: "num", Hidden: true, Width: 50},
	{Name: "check", Label: "Check", Kind: "enum", Words: []string{"ok", "syntax", "no_start"}, Hidden: true, Width: 80},
	{Name: "level", Label: "Watchdog level", Kind: "num", Hidden: true, Width: 50},
	{Name: "code", Label: "Exit code", Kind: "num", Hidden: true, Width: 60},
	{Name: "reason", Label: "Ended", Kind: "enum", Words: []string{"ended", "killed", "timeout", "lost"}, Hidden: true, Width: 80},
	{Name: "file", Label: "Output file", Kind: "text", Hidden: true, Width: 200},
}

// liveCopy is a copy of what is live in a session at one moment.
type liveCopy struct {
	state, detail  string
	since          time.Time
	turn           int
	received, bash int64
	used           int64
	turns          map[int]liveSizes
}

type liveSizes struct{ reply, bash int64 }

// liveSide copies the live side of a session, or returns nil if the session
// was not used since the engine started.
func (e *Engine) liveSide(path string) *liveCopy {
	s := e.live(store.Index(path))
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	received, bash := s.counts()
	out := &liveCopy{state: s.state, detail: s.detail, since: s.since, turn: s.turn, received: received, bash: bash, used: s.used, turns: map[int]liveSizes{}}
	for n, l := range s.liveTurns {
		x := liveSizes{reply: int64(len(l.reply))}
		if l.out != nil {
			x.bash = l.out.delivered()
		}
		out.turns[n] = x
	}
	return out
}

const cellMax = 4000 // the most text of one cell; api/text has all of it

func headOf(o *trak.Object, path string) string {
	if o == nil {
		return ""
	}
	leaf, err := o.Value(path)
	if err != nil || !leaf.Present {
		return ""
	}
	b, _ := leaf.Head(cellMax)
	s := strings.ToValidUTF8(string(b), "")
	if leaf.Len > cellMax {
		s += "…"
	}
	return s
}

func sizeOf(o *trak.Object, path string) int64 {
	if o == nil {
		return 0
	}
	leaf, err := o.Value(path)
	if err != nil || !leaf.Present {
		return 0
	}
	return leaf.Len
}

func turnRow(id string, m uint64, o *trak.Object, view *trak.View, path string, live *liveCopy) (string, map[string]any) {
	started := store.Created(o)
	kind := store.Text(o, "kind")
	c := map[string]any{"kind": kind, "by": store.Text(o, "by"), "depth": 0, "started": started.UnixMilli(), "message": headOf(o, "message"), "chat": chatOf(o, 2*cellMax)}
	if kind == "watchdog" || kind == "timeout" {
		about := store.Num(o, "about")
		c["depth"], c["about"] = 1, about
		if main := store.Obj(view, fmt.Sprintf("%s.turns.%d", path, about)); main != nil {
			from := main
			if l := store.Last(main, "launch"); l != nil {
				from = l
			}
			c["offset"] = started.Sub(store.Created(from)).Milliseconds()
		}
	}
	state := "waiting"
	rep, launch, exit := store.Last(o, "reply"), store.Last(o, "launch"), store.Last(o, "exit")
	if rep != nil {
		state = "approval"
		c["received"], c["summary"], c["check"] = sizeOf(rep, "text"), store.Text(rep, "summary"), store.Text(rep, "check")
		c["used"] = store.Num(rep, "used")
		if l := store.Text(rep, "level"); l != "" {
			c["level"] = store.ParseNum(l)
		}
		if c["check"] != "ok" {
			state = "refused"
		}
	}
	if launch != nil {
		state = "bash"
		if store.Text(launch, "approval") == "rejected" {
			state = "rejected"
		}
		c["file"] = store.Text(launch, "file")
	}
	if exit != nil {
		state = store.Text(exit, "reason")
		c["reason"], c["bash"], c["duration"] = state, store.Num(exit, "bytes"), store.Num(exit, "duration")
		if code := store.Text(exit, "code"); code != "" {
			c["code"] = store.ParseNum(code)
		}
	}
	if r := store.LastValues(o, "result"); r["kind"] != "" {
		c["result"] = r["kind"] + ": " + r["text"]
		if exit != nil {
			state = r["kind"]
		}
	}
	unfinished := exit == nil && state != "refused" && state != "rejected"
	if live != nil {
		if x, ok := live.turns[int(m)]; ok && unfinished {
			if rep == nil {
				c["received"] = x.reply
				if x.reply > 0 {
					state = "generating"
				}
			}
			if launch != nil {
				c["bash"] = x.bash
			}
			if live.turn == int(m) && live.state == "trouble" {
				state = "trouble"
			}
			c["live"] = true
			unfinished = false
		}
	}
	if unfinished && (live != nil || store.LastValues(view, path+".state")["state"] == "idle") {
		state = "stopped"
	}
	c["state"] = state
	return fmt.Sprintf("%s.%d", id, m), c
}

var taskColumns = []Column{
	{Name: "title", Label: "Task", Kind: "text", Width: 260},
	{Name: "status", Label: "Status", Kind: "enum", Words: []string{"open", "complete", "auditing", "accepted", "returned", "fixed", "unaudited"}, Width: 90},
	{Name: "text", Label: "Claim or verdict", Kind: "text", Width: 360},
	{Name: "doc", Label: "Document", Kind: "text", Width: 240},
	{Name: "audit", Label: "Audit session", Kind: "text", Width: 80},
	{Name: "started", Label: "Started", Kind: "time", Width: 130},
}

var statusColumns = []Column{
	{Name: "state", Label: "State", Kind: "state", Width: 100},
	{Name: "since", Label: "For", Kind: "since", Desc: "Time in this state", Width: 80},
	{Name: "detail", Label: "Detail", Kind: "text", Width: 260},
	{Name: "turn", Label: "Turn", Kind: "num", Width: 60},
	{Name: "received", Label: "Received", Kind: "bytes", Desc: "Bytes from the model in this turn", Width: 80},
	{Name: "bash", Label: "Output", Kind: "bytes", Desc: "Bytes printed by bash in this turn", Width: 80},
	{Name: "used", Label: "Context", Kind: "tokens", Width: 90},
	{Name: "notify", Label: "Notifies", Kind: "text", Desc: "Who hears when it stops", Editable: true, Width: 90},
	{Name: "backend", Label: "Backend", Kind: "text", Width: 90},
	{Name: "model", Label: "Model", Kind: "text", Width: 110},
	{Name: "context", Label: "Run context", Kind: "text", Width: 120},
	{Name: "approval", Label: "Approval", Kind: "enum", Words: onOff, Hidden: true, Width: 70},
	{Name: "pending", Label: "Messages waiting", Kind: "num", Hidden: true, Width: 64},
	{Name: "task", Label: "Task", Kind: "text", Hidden: true, Width: 160},
	{Name: "parent", Label: "Parent", Kind: "text", Hidden: true, Width: 64},
	{Name: "name", Label: "Name", Kind: "text", Editable: true, Hidden: true, Width: 160},
}

// usedOf returns how full the model's context was after the last reply. A
// turn that still waits for its reply changes nothing; a compaction empties it.
func usedOf(o *trak.Object) int64 {
	l := store.List(o, "turns")
	if l == nil {
		return 0
	}
	first := int64(0)
	if c := store.Last(o, "contexts"); c != nil {
		first = store.Num(c, "first")
	}
	for i := int64(l.Count()) - 1; i >= first; i-- {
		x, err := l.Item(i)
		if t, ok := x.(*trak.Object); err == nil && ok {
			if r := store.Last(t, "reply"); r != nil {
				return store.Num(r, "used")
			}
		}
	}
	return 0
}

// statusPage is the one-row view of a session.
func (e *Engine) statusPage(view *trak.View, q Query) (*Page, error) {
	path, err := e.sessionPath(q.Params["session"])
	if err != nil {
		return nil, err
	}
	page := &Page{V: view.Version(), Scanning: 1, Columns: statusColumns, Rows: []Row{}}
	o := store.Obj(view, path)
	if o == nil { // not started yet at that time
		return page, nil
	}
	last := store.Last(o, "state")
	st := store.Values(last)
	c := map[string]any{"state": st["state"], "detail": st["detail"], "since": store.Created(last).UnixMilli(), "received": int64(0), "bash": int64(0), "used": int64(0)}
	if t := store.Last(o, "turns"); t != nil {
		c["turn"] = store.Index(t.Path())
		r, x := store.Last(t, "reply"), store.Last(t, "exit")
		c["received"], c["bash"] = sizeOf(r, "text"), store.Num(x, "bytes")
		c["used"] = usedOf(o)
	}
	if q.V == 0 {
		if l := e.liveSide(path); l != nil {
			c["state"], c["detail"], c["since"], c["used"] = l.state, l.detail, l.since.UnixMilli(), l.used
			if len(l.turns) > 0 {
				c["turn"], c["received"], c["bash"] = l.turn, l.received, l.bash
			}
		}
	}
	for _, k := range []string{"backend", "model", "context", "approval"} {
		c[k] = store.Text(o, "settings."+k)
	}
	c["name"], c["parent"], c["pending"] = store.Text(o, "name"), pathID(store.Text(o, "parent")), pendingOf(o)
	c["notify"] = notifyText(store.LastValues(o, "notify"))
	if t := store.Last(o, "tasks"); t != nil {
		c["task"] = store.LastValues(t, "status")["state"] + ": " + store.Text(t, "title")
	}
	page.Total = 1
	page.Rows = append(page.Rows, Row{pathID(path), 0, c})
	return page, nil
}

// listView shows any list, with columns from the schema.
func listView(view *trak.View, path string) (*viewDef, error) {
	l := store.List(view, path)
	if l == nil {
		return nil, fmt.Errorf("there is no list %q", path)
	}
	time := Column{Name: "time", Label: "Written", Kind: "time", Width: 130}
	item := l.Field().Item
	if item.Type == nil {
		return &viewDef{list: path, columns: []Column{{Name: "value", Label: item.Name, Kind: "text", Desc: l.Field().Desc, Width: 400}, time},
			row: func(m uint64, x any) (string, map[string]any) {
				leaf := x.(trak.Leaf)
				c := map[string]any{"value": clip(leaf)}
				if a, err := leaf.Created(); err == nil {
					c["time"] = a.Time.UnixMilli()
				}
				return fmt.Sprintf("%s.%d", path, m), c
			}}, nil
	}
	var cols []Column
	var add func(t *trak.Type, prefix string)
	add = func(t *trak.Type, prefix string) {
		for _, f := range t.Fields {
			c := Column{Name: prefix + f.Name, Label: prefix + f.Name, Desc: f.Desc, Kind: "text", Width: 140}
			leaf := f
			if f.Item != nil {
				leaf = f.Item
			}
			switch {
			case f.Item == nil && f.Type != nil:
				add(f.Type, prefix+f.Name+".")
				continue
			case f.Item != nil && leaf.Type != nil:
				c.Kind, c.Label = "num", c.Label+" (count)"
			case leaf.Kind == trak.KindNum:
				c.Kind = "num"
			case leaf.Kind == trak.KindEnum:
				c.Kind, c.Words = "enum", leaf.Words
			}
			cols = append(cols, c)
		}
	}
	add(item.Type, "")
	return &viewDef{list: path, columns: append(cols, time), row: func(m uint64, x any) (string, map[string]any) {
		o := x.(*trak.Object)
		c := map[string]any{"time": store.Created(o).UnixMilli()}
		for _, col := range cols {
			if strings.HasSuffix(col.Label, " (count)") {
				c[col.Name] = store.Len(o, col.Name)
			} else if leaf, err := o.Value(col.Name); err == nil && leaf.Present {
				if col.Kind == "num" {
					c[col.Name] = store.ParseNum(leaf.String())
				} else {
					c[col.Name] = clip(leaf)
				}
			}
		}
		return fmt.Sprintf("%s.%d", path, m), c
	}}, nil
}

func clip(l trak.Leaf) string {
	b, _ := l.Head(cellMax)
	s := strings.ToValidUTF8(string(b), "")
	if l.Len > cellMax {
		s += "…"
	}
	return s
}

// TurnText returns a part of a turn in full: prompt, message, reply or
// output. While the turn runs it is what there is so far. turn is a key of the
// turns view, such as s12.40.
func (e *Engine) TurnText(turn, part string, v uint64) (string, error) {
	id, num, ok := strings.Cut(turn, ".")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || n < 0 {
		return "", fmt.Errorf("%q is not a turn such as s12.40", turn)
	}
	path, err := e.sessionPath(id)
	if err != nil {
		return "", err
	}
	view, err := e.at(v)
	if err != nil {
		return "", err
	}
	o := store.Obj(view, fmt.Sprintf("%s.turns.%d", path, n))
	if o == nil {
		return "", fmt.Errorf("there is no turn %s", turn)
	}
	var text string
	found := true
	switch part {
	case "prompt", "message":
		text = store.Text(o, part)
	case "reply":
		r := store.Last(o, "reply")
		text, found = store.Text(r, "text"), r != nil
	case "output":
		x := store.Last(o, "exit")
		text, found = store.Text(x, "output"), x != nil
	default:
		return "", fmt.Errorf("no part %q: prompt, message, reply or output", part)
	}
	if !found && v == 0 {
		if s := e.live(store.Index(path)); s != nil {
			s.mu.Lock()
			if l := s.liveTurns[n]; l != nil {
				if part == "reply" {
					text = string(l.reply)
				} else if l.out != nil {
					text = string(l.out.visible())
				}
			}
			s.mu.Unlock()
		}
	}
	return strings.ToValidUTF8(text, "�"), nil
}

// Part is one text of a turn, cut to a maximum.
type Part struct {
	Text string `json:"text"`
	Size int    `json:"size"` // all of it, in bytes
}

// TurnTexts returns the prompt, reply and output of a turn at once, each at
// most max bytes.
func (e *Engine) TurnTexts(turn string, max int, v uint64) (map[string]Part, error) {
	out := map[string]Part{}
	for _, part := range []string{"prompt", "reply", "output"} {
		t, err := e.TurnText(turn, part, v)
		if err != nil {
			return nil, err
		}
		p := Part{t, len(t)}
		if max > 0 && len(t) > max {
			p.Text = strings.ToValidUTF8(t[:max], "")
		}
		out[part] = p
	}
	return out, nil
}
