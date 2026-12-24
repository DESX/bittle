package history

import (
	"errors"
	"fmt"
	"time"

	trak "github.com/desx/trak/go"
)

// item is one item of a session's record, as history reads it.
type item struct {
	ID       string // its record path, such as "sessions.0.inbox.3"
	Version  uint64 // the file's order
	Turn     int    // the prompt it belongs to, from 1 (see turner)
	Time     time.Time
	List     string // inbox, messages, replies or programs
	Source   string // inbox: who sent it
	Kind     string // programs: job, watchdog or monitor; messages: start, chat, done or blocked
	Use      string // replies: run, not_run, refused, notes, dropped, failed
	Text     string
	Program  int     // programs: its number, from 1; messages: the program it came from
	Watchdog bool    // messages: from a watchdog program
	File     string  // programs: the file of its full output
	End      *ending // programs: how it ended; nil while it runs
}

// ending is how a program ended, as the record keeps it.
type ending struct {
	Created    trak.Append `trak:",created"`
	How        string
	Bytes      int64
	Head, Tail string
}

// The lists history reads. A session's other lists are the host's own.
var lists = []string{"inbox", "messages", "replies", "programs"}

// session reads one session of one view of the file.
type session struct {
	v       *trak.View
	at      string // "sessions.N"
	prompts *trak.List
	lists   map[string]*trak.List // those the session has: messages is messaging's
	ends    bool                  // read each program's file and end, not only its text
}

var errNoSession = errors.New("no such session")

// open reads session n, from 1, as the file is now.
func open(f *trak.File, n int) (*session, error) {
	v := f.Latest()
	all, err := v.List("sessions")
	if err != nil {
		return nil, err
	}
	if n < 1 || uint64(n) > all.Count() {
		return nil, fmt.Errorf("%w: %d", errNoSession, n)
	}
	s := &session{v: v, at: fmt.Sprintf("sessions.%d", n-1), lists: map[string]*trak.List{}}
	if s.prompts, err = v.List(s.at + ".prompts"); err != nil {
		return nil, err
	}
	for _, name := range lists {
		l, err := v.List(s.at + "." + name)
		switch {
		case err == nil:
			s.lists[name] = l
		case name != "messages": // only messaging's list may be missing
			return nil, err
		}
	}
	return s, nil
}

// turns is the number of prompts so far.
func (s *session) turns() int { return int(s.prompts.Len()) }

// version is the version of row r of l.
func version(l *trak.List, r uint64) (uint64, error) {
	var a trak.Append
	err := l.Range(r, r+1, func(_ uint64, x any) error {
		var err error
		switch x := x.(type) {
		case *trak.Object:
			a, err = x.Created()
		case trak.Leaf:
			a, err = x.Created()
		}
		return err
	})
	return a.Version, err
}

// after is the first row of l whose item came after version v, or its
// length. It reads the items' own versions, from a guess of where v is:
// List.After would read the stretch of the file around v, which costs more
// where sessions interleave.
func (s *session) after(l *trak.List, v uint64) (uint64, error) {
	guess := float64(l.Len()) * float64(v) / float64(s.v.Version()+1)
	return near(l, v, uint64(guess), 0, l.Len())
}

// bisect is after for rows lo to hi.
func bisect(l *trak.List, v, lo, hi uint64) (uint64, error) {
	for lo < hi {
		mid := lo + (hi-lo)/2
		x, err := version(l, mid)
		if err != nil {
			return 0, err
		}
		if x > v {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo, nil
}

// A turn is a prompt and what followed it. An item belongs to the last
// prompt before it, except a message in the inbox, which belongs to the
// prompt that tells it to the model: the next one. A message that no prompt
// has told yet is in turn turns()+1.
//
// turner counts the prompts before each version it is asked about. Asked in
// the file's order, as a read or a merge does, it moves forward by galloping,
// so a read costs about one prompt's version per turn it passes.
type turner struct {
	s    *session
	n    uint64 // prompts known to be before the last version asked
	next uint64 // the version of prompt row n, if known; 0: not known
	last uint64 // the last version asked
}

func (t *turner) turn(list string, v uint64) (int, error) {
	n, err := t.before(v)
	if list == "inbox" {
		n++
	}
	return int(n), err
}

func (t *turner) before(v uint64) (uint64, error) {
	p, total := t.s.prompts, t.s.prompts.Len()
	var n uint64
	var err error
	switch {
	case t.last == 0 || v < t.last: // nothing known, or asked out of order
		n, err = t.s.after(p, v)
	case t.n == total || t.next > v:
		t.last = v
		return t.n, nil
	default: // in order: on from the last answer
		n, err = near(p, v, t.n, t.n, total)
	}
	t.last = v
	if err != nil {
		return 0, err
	}
	t.n, t.next = n, 0
	if n < total {
		t.next, err = version(p, n)
	}
	return n, err
}

// bounds gives the rows of a list whose items are in turns a to b.
func (s *session) bounds(list string, a, b int) (lo, hi uint64, err error) {
	if lo, err = s.start(list, a); err != nil {
		return 0, 0, err
	}
	if hi, err = s.start(list, b+1); err != nil {
		return 0, 0, err
	}
	return min(lo, hi), hi, nil
}

// start is the first row of a list in turn t or later.
func (s *session) start(list string, t int) (uint64, error) {
	l := s.lists[list]
	// The turn's items come after its prompt, and its messages after the
	// prompt before.
	if list == "inbox" {
		t--
	}
	switch {
	case t < 1:
		return 0, nil
	case t > s.turns():
		return l.Len(), nil
	}
	v, err := version(s.prompts, uint64(t-1))
	if err != nil {
		return 0, err
	}
	return s.after(l, v)
}

// record is every field of the lists history reads; each has some of them.
type record struct {
	Created  trak.Append `trak:",created"`
	Path     string      `trak:",path"`
	Source   string
	Kind     string
	Use      string
	Text     string
	Prompt   int
	Program  int
	Watchdog bool
	Output   *trak.List
	End      *trak.List
}

// read gives the items of rows lo to hi of a list, in order.
func (s *session) read(t *turner, list string, lo, hi uint64, fn func(item) error) error {
	return s.lists[list].Range(lo, hi, func(m uint64, x any) error {
		it := item{List: list}
		switch x := x.(type) {
		case trak.Leaf: // a list of texts, as messaging's may be
			a, err := x.Created()
			if err != nil {
				return err
			}
			it.ID, it.Version, it.Time, it.Text = x.Path, a.Version, a.Time, x.String()
		case *trak.Object:
			var r record
			if err := x.Decode(&r); err != nil {
				return err
			}
			it.ID, it.Version, it.Time = r.Path, r.Created.Version, r.Created.Time
			it.Source, it.Kind, it.Use, it.Text = r.Source, r.Kind, r.Use, r.Text
			if list == "messages" {
				it.Program, it.Watchdog = r.Program, r.Watchdog
			}
			if list == "replies" {
				it.Turn = r.Prompt + 1
			}
			if list == "programs" {
				it.Program = int(m) + 1
				if s.ends {
					if err := program(&it, r); err != nil {
						return err
					}
				}
			}
		}
		if it.Turn == 0 {
			var err error
			if it.Turn, err = t.turn(list, it.Version); err != nil {
				return err
			}
		}
		return fn(it)
	})
}

// program reads a program's file and end.
func program(it *item, r record) error {
	files, err := trak.Items[string](r.Output, 0, 1)
	if err != nil {
		return err
	}
	ends, err := trak.Items[ending](r.End, max(r.End.Len(), 1)-1, r.End.Len())
	if len(files) > 0 {
		it.File = files[0]
	}
	if len(ends) > 0 {
		it.End = &ends[0]
	}
	return err
}

// cursor reads rows of one list in pieces, for a merge.
type cursor struct {
	s       *session
	t       *turner
	list    string
	row, hi uint64
	buf     []item
	piece   uint64 // rows the next read takes: from 8, doubled to 64
}

// peek is the cursor's next item, or nil at its end.
func (c *cursor) peek() (*item, error) {
	if len(c.buf) == 0 && c.row < c.hi {
		c.piece = min(max(c.piece*2, 8), 64)
		end := min(c.row+c.piece, c.hi)
		if err := c.s.read(c.t, c.list, c.row, end, func(it item) error {
			c.buf = append(c.buf, it)
			return nil
		}); err != nil {
			return nil, err
		}
		c.row = end
	}
	if len(c.buf) == 0 {
		return nil, nil
	}
	return &c.buf[0], nil
}

// merge gives the items of the cursors in the file's order, until fn says
// stop or they end.
func merge(cs []*cursor, fn func(item) (more bool, err error)) error {
	for {
		var next *cursor
		var first *item
		for _, c := range cs {
			it, err := c.peek()
			if err != nil {
				return err
			}
			if it != nil && (first == nil || it.Version < first.Version) {
				next, first = c, it
			}
		}
		if next == nil {
			return nil
		}
		it := *first
		next.buf = next.buf[1:]
		more, err := fn(it)
		if err != nil || !more {
			return err
		}
	}
}

// near is after for rows lo to hi, searched from a row close to the answer:
// it gallops from hint, so what it reads lies close together, which costs
// far less than rows spread over the list.
func near(l *trak.List, v, hint, lo, hi uint64) (uint64, error) {
	hint = min(max(hint, lo), hi)
	if hint < hi {
		x, err := version(l, hint)
		if err != nil {
			return 0, err
		}
		if x <= v { // further on
			lo = hint + 1
			for d := uint64(1); lo+d-1 < hi; d *= 2 {
				r := lo + d - 1
				if x, err = version(l, r); err != nil {
					return 0, err
				}
				if x > v {
					hi = r
					break
				}
				lo = r + 1
			}
			return bisect(l, v, lo, hi)
		}
		hi = hint
	}
	for d := uint64(1); hi >= lo+d; d *= 2 { // further back
		r := hi - d
		x, err := version(l, r)
		if err != nil {
			return 0, err
		}
		if x <= v {
			lo = r + 1
			break
		}
		hi = r
	}
	return bisect(l, v, lo, hi)
}

// locate gives the rows of the lists at which the items from offset o of
// their merge begin: the rows that hold the o-th item's version. A first
// guess gives each list its share of o; versions are tried near it, wider
// each time, until two of them bound the o-th item's; then their interval is
// bisected. Each list's rows are searched from where the last version tried
// left them, so what is read lies close together.
func (s *session) locate(names []string, o uint64) ([]uint64, error) {
	k := len(names)
	lo, hi, guess, rows := make([]uint64, k), make([]uint64, k), make([]uint64, k), make([]uint64, k)
	var total uint64
	for i, name := range names {
		hi[i] = s.lists[name].Len()
		total += hi[i]
	}
	if o == 0 {
		return lo, nil
	}
	if o >= total {
		return hi, nil
	}
	largest := 0
	for i := range names {
		guess[i] = o * hi[i] / total
		if hi[i] > hi[largest] {
			largest = i
		}
	}
	count := func(v uint64) (uint64, error) {
		var n uint64
		for i, name := range names {
			r, err := near(s.lists[name], v, guess[i], lo[i], hi[i])
			if err != nil {
				return 0, err
			}
			rows[i], guess[i] = r, r
			n += r
		}
		return n, nil
	}
	// The o-th item's version is in (vlo, vhi]; lo and hi count the items
	// up to vlo and vhi. Once the items up to a version are o, those rows
	// are the answer.
	vlo, vhi, nlo, nhi := uint64(0), s.v.Version(), uint64(0), total
	gap := max(vhi/total, 1) // versions per item, about
	v, err := version(s.lists[names[largest]], max(guess[largest], 1)-1)
	if err != nil {
		return nil, err
	}
	for step := 0; vhi-vlo > 1; step++ {
		n, err := count(v)
		switch {
		case err != nil:
			return nil, err
		case n == o:
			return rows, nil
		case n < o:
			vlo, nlo = v, n
			copy(lo, rows)
		default:
			vhi, nhi = v, n
			copy(hi, rows)
		}
		switch {
		case step < 8 && (nlo == 0 || nhi == total): // widen until bounded
			if n < o {
				v += (o-n)*gap<<step + 1
			} else {
				v -= min(v, (n-o)*gap<<step+1)
			}
		case step%2 == 0: // where the o-th item would be if they came evenly
			v = vlo + 1 + uint64(float64(vhi-vlo-1)*float64(o-nlo)/float64(nhi-nlo))
		default:
			v = vlo + (vhi-vlo)/2
		}
		v = min(max(v, vlo+1), vhi-1)
	}
	return hi, nil
}
