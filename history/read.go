package history

import (
	"errors"
	"fmt"
	"math"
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

// session reads one session of one view of the file.
type session struct {
	v       *trak.View
	at      string // "sessions.N"
	prompts *trak.List
	lists   map[string]*trak.List // inbox, replies, programs, and messaging's messages if it is on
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
	for _, name := range []string{"inbox", "messages", "replies", "programs"} {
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
	err := l.Range(r, r+1, func(_ uint64, x any) (err error) {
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

// guess is where version v would be among l's rows: a list's versions grow
// about evenly with its rows.
func (s *session) guess(l *trak.List, v uint64) uint64 {
	return uint64(float64(l.Len()) * float64(v) / float64(s.v.Version()+1))
}

// after is the first row of l whose item came after version v, or its
// length, searched from a guess. (List.After reads the stretch of the file
// around v, which costs more where sessions interleave.)
func (s *session) after(l *trak.List, v uint64) (uint64, error) {
	return near(l, v, s.guess(l, v), 0, l.Len())
}

// near is the first row of lo to hi whose version is above v, or hi. It
// gallops away from hint, then bisects, so the rows it reads lie close
// together, which costs far less than rows spread over the list: each
// stretch of rows has index lines of its own.
func near(l *trak.List, v, hint, lo, hi uint64) (uint64, error) {
	above := func(r uint64) (bool, error) {
		x, err := version(l, r)
		return x > v, err
	}
	hint = min(max(hint, lo), hi)
	forward := hint < hi
	if forward {
		up, err := above(hint)
		if err != nil {
			return 0, err
		}
		if forward = !up; up {
			hi = hint
		} else {
			lo = hint + 1
		}
	}
	for d := uint64(1); d <= hi-lo; d *= 2 {
		r := hi - d // back from hint
		if forward {
			r = lo + d - 1
		}
		up, err := above(r)
		switch {
		case err != nil:
			return 0, err
		case up:
			hi = r
		default:
			lo = r + 1
		}
		if up == forward {
			break // the answer is bounded
		}
	}
	for lo < hi {
		mid := lo + (hi-lo)/2
		up, err := above(mid)
		if err != nil {
			return 0, err
		}
		if up {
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
// turner counts the prompts before each version it is asked, which must
// grow, as in a merge. It moves on from its last answer, so a read costs
// about one prompt's version per turn it passes. A version far ahead, more
// versions than 16 prompts take, as a search's rows may be, it finds from a
// guess.
type turner struct {
	s    *session
	n    uint64 // prompts before the last version asked
	next uint64 // the version of prompt n; 0 before the first ask
}

func (t *turner) turn(list string, v uint64) (int, error) {
	if p := t.s.prompts; t.next == 0 || v > t.next {
		hint := t.n
		if t.next == 0 || v-t.next > 16*(t.s.v.Version()/max(p.Len(), 1)) {
			hint = max(hint, t.s.guess(p, v)) // far ahead: from a guess
		}
		n, err := near(p, v, hint, t.n, p.Len())
		if t.n, t.next = n, math.MaxUint64; err == nil && n < p.Len() {
			t.next, err = version(p, n)
		}
		if err != nil {
			return 0, err
		}
	}
	if list == "inbox" {
		return int(t.n) + 1, nil
	}
	return int(t.n), nil
}

// start is the first row of a list in turn t or later: after the turn's
// prompt, or for the inbox after the prompt before it.
func (s *session) start(list string, t int) (uint64, error) {
	if list == "inbox" {
		t--
	}
	switch l := s.lists[list]; {
	case t < 1:
		return 0, nil
	case t > s.turns():
		return l.Len(), nil
	default:
		v, err := version(s.prompts, uint64(t-1))
		if err != nil {
			return 0, err
		}
		return s.after(l, v)
	}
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

// read gives the items of rows lo to hi of a list, in order. Only a reply
// has its turn yet: merge gives the others theirs.
func (s *session) read(list string, lo, hi uint64, fn func(item) error) error {
	return s.lists[list].Range(lo, hi, func(m uint64, x any) error {
		it := item{List: list}
		if x, ok := x.(trak.Leaf); ok { // a list of texts, as messaging's may be
			a, err := x.Created()
			it.ID, it.Version, it.Time, it.Text = x.Path, a.Version, a.Time, x.String()
			if err != nil {
				return err
			}
			return fn(it)
		}
		var r record
		if err := x.(*trak.Object).Decode(&r); err != nil {
			return err
		}
		it.ID, it.Version, it.Time = r.Path, r.Created.Version, r.Created.Time
		it.Source, it.Kind, it.Use, it.Text = r.Source, r.Kind, r.Use, r.Text
		switch list {
		case "messages":
			it.Program, it.Watchdog = r.Program, r.Watchdog
		case "replies":
			it.Turn = r.Prompt + 1
		case "programs":
			it.Program = int(m) + 1
			if !s.ends {
				break
			}
			files, err := trak.Items[string](r.Output, 0, 1)
			if err != nil {
				return err
			}
			ends, err := trak.Items[ending](r.End, max(r.End.Len(), 1)-1, r.End.Len())
			if err != nil {
				return err
			}
			if len(files) > 0 {
				it.File = files[0]
			}
			if len(ends) > 0 {
				it.End = &ends[0]
			}
		}
		return fn(it)
	})
}

// cursor reads rows of one list in pieces, for a merge.
type cursor struct {
	s       *session
	list    string
	row, hi uint64
	buf     []item
	piece   uint64 // rows the next read takes: from 4, doubled to 64
}

// peek is the cursor's next item, or nil at its end.
func (c *cursor) peek() (*item, error) {
	if len(c.buf) == 0 && c.row < c.hi {
		c.piece = min(max(c.piece*2, 4), 64)
		end := min(c.row+c.piece, c.hi)
		if err := c.s.read(c.list, c.row, end, func(it item) error {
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

// merge gives the items of the cursors in the file's order, each with its
// turn, until fn says stop or they end.
func (s *session) merge(cs []*cursor, fn func(item) (more bool, err error)) error {
	t := &turner{s: s}
	for {
		var next *cursor
		for _, c := range cs {
			it, err := c.peek()
			if err != nil {
				return err
			}
			if it != nil && (next == nil || it.Version < next.buf[0].Version) {
				next = c
			}
		}
		if next == nil {
			return nil
		}
		it := next.buf[0]
		next.buf = next.buf[1:]
		var err error
		if it.Turn == 0 {
			if it.Turn, err = t.turn(it.List, it.Version); err != nil {
				return err
			}
		}
		if more, err := fn(it); err != nil || !more {
			return err
		}
	}
}

// locate gives the rows of the lists at which the items from offset o of
// their merge begin: the rows of a version up to which they hold o items.
// The first version tried is that of the largest list's share of o; the
// next ones move out from it, wider each time, until the answer is bounded
// on both sides, then each step guesses where o would be if the items came
// evenly, and every other step halves. Each list is searched from where the
// last version tried left it, so what is read lies close together.
func (s *session) locate(names []string, o uint64) ([]uint64, error) {
	lo, hi, rows := make([]uint64, len(names)), make([]uint64, len(names)), make([]uint64, len(names))
	var total uint64
	largest := 0
	for i, name := range names {
		if hi[i] = s.lists[name].Len(); hi[i] > hi[largest] {
			largest = i
		}
		total += hi[i]
	}
	switch {
	case o == 0:
		return lo, nil
	case o >= total:
		return hi, nil
	}
	for i := range rows {
		rows[i] = o * hi[i] / total
	}
	v, err := version(s.lists[names[largest]], max(rows[largest], 1)-1)
	vlo, vhi, nlo, nhi := uint64(0), s.v.Version(), uint64(0), total
	gap := max(vhi/total, 1) // versions per item, about
	for step := 0; err == nil && vhi-vlo > 1; step++ {
		var n uint64
		for i, name := range names {
			if rows[i], err = near(s.lists[name], v, rows[i], lo[i], hi[i]); err != nil {
				return nil, err
			}
			n += rows[i]
		}
		switch {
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
		case step < 8 && (nlo == 0 || nhi == total): // not bounded yet
			if n < o {
				v += (o-n)*gap<<step + 1
			} else {
				v -= min(v, (n-o)*gap<<step+1)
			}
		case step%2 == 0:
			v = vlo + 1 + uint64(float64(vhi-vlo-1)*float64(o-nlo)/float64(nhi-nlo))
		default:
			v = vlo + (vhi-vlo)/2
		}
		// The o-th item's version is in (vlo, vhi], and a version holds one
		// item at most, so this interval should not close before n is o; if
		// it does, the rows up to vhi are the answer.
		v = min(max(v, vlo+1), vhi-1)
	}
	if err != nil {
		return nil, err
	}
	return hi, nil
}
