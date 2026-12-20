package bittle

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle/internal/store"
)

// A sorted, filtered or searched view needs a look at every row. That happens
// in the background, once for each question, and pages show what is found so
// far. The result is kept while somebody asks for it.

type indexCache struct {
	mu  sync.Mutex
	all map[string]*index
}

type index struct {
	mu      sync.Mutex
	used    time.Time
	nums    []uint64 // item numbers, in view order
	version uint64   // what nums is about
	seen    uint64   // how many items there were
	share   float64  // looked at
	ready   bool     // nums is complete for version
	busy    chan struct{}
	cancel  context.CancelFunc
	ended   time.Time
	took    time.Duration
	err     error
}

const maxIndexes = 24

// rows returns the item numbers of a question, as far as they are known, and
// the share of the list looked at.
func (c *indexCache) rows(e *Engine, name string, q Query) ([]uint64, float64, error) {
	key := fmt.Sprintf("%s\n%d\n%s\n%q", name, q.V, q.Sort, q.Text)
	for _, k := range sortedKeys(q.Params) {
		key += fmt.Sprintf("\np %s %q", k, q.Params[k])
	}
	for _, k := range sortedKeys(q.Filter) {
		key += fmt.Sprintf("\nf %s %q", k, q.Filter[k])
	}
	c.mu.Lock()
	if c.all == nil {
		c.all = map[string]*index{}
	}
	x := c.all[key]
	if x == nil {
		x = &index{}
		c.all[key] = x
		c.evict(key)
	}
	c.mu.Unlock()

	x.mu.Lock()
	x.used = time.Now()
	stale := !x.ready || q.V == 0 && x.version != e.w.Version()
	// A list that changes all the time must not be scanned all the time.
	if stale && x.busy == nil && (!x.ready || time.Since(x.ended) > 2*x.took) {
		ctx, cancel := context.WithCancel(e.ctx)
		x.busy, x.cancel = make(chan struct{}), cancel
		go x.scan(ctx, e, name, q)
	}
	busy := x.busy
	x.mu.Unlock()
	if busy != nil { // most scans are done in no time
		select {
		case <-busy:
		case <-time.After(150 * time.Millisecond):
		}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	share := x.share
	if x.ready {
		share = 1
	}
	return x.nums, share, x.err
}

// evict drops the index that was not used for the longest time. The caller
// holds c.mu.
func (c *indexCache) evict(keep string) {
	for len(c.all) > maxIndexes {
		oldest, when := "", time.Now().Add(time.Hour)
		for k, x := range c.all {
			x.mu.Lock()
			if k != keep && x.used.Before(when) {
				oldest, when = k, x.used
			}
			x.mu.Unlock()
		}
		x := c.all[oldest]
		x.mu.Lock()
		if x.cancel != nil {
			x.cancel()
		}
		x.mu.Unlock()
		delete(c.all, oldest)
	}
}

type found struct {
	m   uint64
	num float64
	str string
}

func (x *index) scan(ctx context.Context, e *Engine, name string, q Query) {
	began := time.Now()
	view, err := e.at(q.V)
	var d *viewDef
	if err == nil {
		d, err = e.view(name, view, q.V == 0, q.Params)
	}
	var l *trak.List
	if err == nil {
		if l = store.List(view, d.list); l == nil {
			err = fmt.Errorf("there is no list %s", d.list)
		}
	}
	col, desc := strings.CutPrefix(q.Sort, "-")
	kinds := map[string]string{}
	if err == nil {
		for _, c := range d.columns {
			kinds[c.Name] = c.Kind
		}
		if _, ok := kinds[col]; col != "" && !ok {
			err = fmt.Errorf("the view %s has no column %q", name, col)
		}
	}
	var hits []found
	var from, total uint64
	x.mu.Lock()
	first := !x.ready
	if err == nil {
		total = l.Len()
		if d.all {
			total = l.Count()
		}
		// Only the last few rows of a growing list can have changed.
		if d.grows && col == "" && x.ready && x.seen <= total {
			if x.seen > 4 {
				from = x.seen - 4
			}
			for _, m := range x.nums {
				if m < from {
					hits = append(hits, found{m: m})
				}
			}
		}
	}
	x.mu.Unlock()

	needle := strings.ToLower(q.Text)
	has := func(s string) bool { return strings.Contains(strings.ToLower(s), needle) }
	one := func(m uint64, item any) error {
		if d.keep != nil && !d.keep(item) {
			return nil
		}
		var cells map[string]any
		if col != "" || needle != "" || len(q.Filter) > 0 {
			_, cells = d.row(m, item)
		}
		for k, want := range q.Filter {
			if !matches(cells[k], want, kinds[k]) {
				return nil
			}
		}
		if needle != "" {
			ok := false
			for k, v := range cells {
				if s, is := v.(string); is && (kinds[k] == "text" || kinds[k] == "state" || kinds[k] == "enum") && has(s) {
					ok = true
					break
				}
			}
			if !ok && (d.text == nil || !d.text(item, has)) {
				return nil
			}
		}
		f := found{m: m}
		switch v := cells[col].(type) {
		case string:
			f.str = strings.ToLower(v)
		case int64:
			f.num = float64(v)
		case int:
			f.num = float64(v)
		}
		hits = append(hits, f)
		return nil
	}
	const chunk = 500
	for at := from; err == nil && at < total; at += chunk {
		if err = ctx.Err(); err != nil {
			break
		}
		visit := l.Range
		if d.all {
			visit = l.RangeAll
		}
		err = visit(at, min(at+chunk, total), one)
		if first {
			nums := numbers(hits)
			x.mu.Lock()
			x.nums, x.share = nums, float64(min(at+chunk, total))/float64(total)*0.999
			x.mu.Unlock()
		}
	}
	if col != "" {
		sort.SliceStable(hits, func(i, j int) bool {
			a, b := hits[i], hits[j]
			if desc {
				a, b = b, a
			}
			if a.num != b.num {
				return a.num < b.num
			}
			return a.str < b.str
		})
	}
	nums := numbers(hits)
	x.mu.Lock()
	if x.err = err; err == nil {
		x.nums, x.version, x.seen, x.ready, x.share = nums, view.Version(), total, true, 1
	}
	x.ended, x.took = time.Now(), time.Since(began)
	x.cancel()
	close(x.busy)
	x.busy, x.cancel = nil, nil
	x.mu.Unlock()
}

func numbers(hits []found) []uint64 {
	out := make([]uint64, len(hits))
	for i, h := range hits {
		out[i] = h.m
	}
	return out
}

// matches tests a filter: numbers take >, < and =, words a comma-separated
// choice, text any part of it.
func matches(v any, want, kind string) bool {
	want = strings.TrimSpace(want)
	if want == "" {
		return true
	}
	var num float64
	switch x := v.(type) {
	case int64:
		num = float64(x)
	case int:
		num = float64(x)
	case string:
		low := strings.ToLower(x)
		if kind == "enum" || kind == "state" {
			for _, w := range strings.Split(strings.ToLower(want), ",") {
				if strings.HasPrefix(low, strings.TrimSpace(w)) {
					return true
				}
			}
			return false
		}
		return strings.Contains(low, strings.ToLower(want))
	case nil:
		return false
	}
	op := want[0]
	if op == '<' || op == '>' || op == '=' {
		want = strings.TrimSpace(want[1:])
	}
	limit, err := strconv.ParseFloat(want, 64)
	if err != nil {
		return false
	}
	switch op {
	case '<':
		return num < limit
	case '>':
		return num > limit
	}
	return num == limit
}
