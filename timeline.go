package bittle

import (
	"sort"
	"time"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle/internal/store"
)

// Span is a stretch of time in one state: from and to in ms since 1970, and
// the state.
type Span [3]any

// Timeline is what the timing strip draws.
type Timeline struct {
	Start int64  `json:"start"` // when the session began
	End   int64  `json:"end"`   // now, or the moment looked at
	Spans []Span `json:"spans"`
}

// Timeline returns the states of a session between two times, drawn px wide.
// When states change faster than pixels, each pixel gets the state at its
// start. from and to of 0 mean the whole session.
func (e *Engine) Timeline(id string, from, to int64, px int, v uint64) (*Timeline, error) {
	path, err := e.sessionPath(id)
	if err != nil {
		return nil, err
	}
	view, err := e.at(v)
	if err != nil {
		return nil, err
	}
	out := &Timeline{Spans: []Span{}}
	o := store.Obj(view, path)
	if o == nil {
		return out, nil
	}
	out.Start, out.End = store.Created(o).UnixMilli(), view.Time().UnixMilli()
	if v == 0 {
		out.End = max(out.End, time.Now().UnixMilli())
	}
	if from == 0 {
		from = out.Start
	}
	if to == 0 {
		to = out.End
	}
	from, to = max(from, out.Start), min(to, out.End)
	l := store.List(o, "state")
	if l == nil || l.Count() == 0 || to <= from {
		return out, nil
	}
	px = max(10, min(px, 5000))
	n := int(l.Count())
	at := func(i int) *trak.Object {
		x, err := l.Item(int64(i))
		if err != nil {
			return nil
		}
		s, _ := x.(*trak.Object)
		return s
	}
	// index finds the state in force at t, at or after lo.
	index := func(t int64, lo int) int {
		i := lo + sort.Search(n-lo, func(i int) bool { return store.Created(at(lo+i)).UnixMilli() > t })
		return max(i-1, 0)
	}
	add := func(a, b int64, state string) {
		if k := len(out.Spans); k > 0 && out.Spans[k-1][2] == state {
			out.Spans[k-1][1] = b
			return
		}
		out.Spans = append(out.Spans, Span{a, b, state})
	}
	first := index(from, 0)
	last := index(to, first)
	if last-first <= 2*px {
		for i := first; i <= last; i++ {
			s := at(i)
			a, b := max(from, store.Created(s).UnixMilli()), to
			if i < last {
				b = store.Created(at(i + 1)).UnixMilli()
			}
			if b > a {
				add(a, b, store.Text(s, "state"))
			}
		}
		return out, nil
	}
	step := float64(to-from) / float64(px)
	i := first
	for p := 0; p < px; p++ {
		a, b := from+int64(float64(p)*step), from+int64(float64(p+1)*step)
		i = index(a, i)
		if b > a {
			add(a, b, store.Text(at(i), "state"))
		}
	}
	return out, nil
}
