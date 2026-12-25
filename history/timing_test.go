package history

import (
	"context"
	"io"
	"net/url"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"

	trak "github.com/desx/trak/go"
)

// fresh opens the file as a new process would, with nothing read yet.
func fresh(t testing.TB, path string) *trak.File {
	t.Helper()
	f, err := trak.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func get(t testing.TB, f *trak.File, query string) *Page {
	t.Helper()
	q, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	p, err := serve(context.Background(), f, q.Get, func() (func(), bool) { return func() {}, true })
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return p
}

// timed runs fn on a fresh file, three times, and checks the median.
func timed(t *testing.T, path, what string, limit time.Duration, fn func(f *trak.File)) {
	t.Helper()
	var took []time.Duration
	runs := 3
	if limit >= time.Second {
		runs = 1
	}
	for range runs {
		f := fresh(t, path)
		runtime.GC()
		began := time.Now()
		fn(f)
		took = append(took, time.Since(began))
		f.Close()
	}
	slices.Sort(took)
	median := took[len(took)/2]
	t.Logf("%-55s %8.2f ms (slowest %.2f, target %v)", what, ms(median), ms(took[len(took)-1]), limit)
	if median > limit {
		t.Errorf("%s took %v, more than %v", what, median, limit)
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// TestTiming checks the targets of ARCHITECTURE section 4 (b) on a session
// of 10,000 turns: alone in its file, and among 49 others. Timings mean
// something only on a quiet machine, so it runs only when asked for:
// BITTLE_TIMING=1 go test -run TestTiming ./history/
func TestTiming(t *testing.T) {
	if raceOn || testing.Short() || os.Getenv("BITTLE_TIMING") == "" {
		t.Skip("timings only with BITTLE_TIMING=1, on a quiet machine, without -race")
	}
	for _, c := range []struct {
		name          string
		others, turns int
	}{{"alone", 0, 0}, {"with 49 others", 49, 1000}} {
		if only := os.Getenv("TIMING_ONLY"); only != "" && only != c.name {
			continue
		}
		path := big(t, 10000, c.others, c.turns)
		st, _ := os.Stat(path)
		t.Logf("%s: %d MB", c.name, st.Size()>>20)
		ms := 10 * time.Millisecond
		timed(t, path, c.name+": last 50, user and agent", ms, func(f *trak.File) {
			if p := get(t, f, "session=1&offset=-50&limit=50"); len(p.Rows) != 50 {
				t.Errorf("%d rows", len(p.Rows))
			}
		})
		timed(t, path, c.name+": last 50, all four lists", ms, func(f *trak.File) {
			get(t, f, "session=1&offset=-50&limit=50&lists=inbox,messages,replies,programs")
		})
		for _, o := range []string{"1000", "6543", "11000"} {
			timed(t, path, c.name+": 100 from "+o+", user and agent", ms, func(f *trak.File) {
				if p := get(t, f, "session=1&offset="+o); len(p.Rows) != 100 {
					t.Errorf("%d rows", len(p.Rows))
				}
			})
			timed(t, path, c.name+": 100 from "+o+", all four lists", ms, func(f *trak.File) {
				get(t, f, "session=1&offset="+o+"&lists=inbox,messages,replies,programs")
			})
		}
		timed(t, path, c.name+": turn 5000, user and agent", ms, func(f *trak.File) {
			get(t, f, "session=1&turn=5000")
		})
		// The chat's search: the newest 50 matches of its four lists, of a
		// text found often, one found four times, and one nowhere.
		for _, q := range []string{"exit+code", "notes+at", "nobody+wrote+this"} {
			chat := "session=1&lists=inbox,agent,programs,replies&limit=50&q=" + q
			timed(t, path, c.name+": search "+q+", newest 50", 100*time.Millisecond, func(f *trak.File) {
				get(t, f, chat+"&before=0")
			})
			timed(t, path, c.name+": search "+q+", counted, the last 50", time.Second, func(f *trak.File) {
				get(t, f, chat+"&offset=-50")
			})
		}
		timed(t, path, c.name+": scripts --last 50", ms, func(f *trak.File) {
			write(f, 1, query{Kind: "scripts", Last: 50}, io.Discard)
		})
		for _, kind := range []string{"user", "agent", "scripts", "outputs", "watchdog", "compactions"} {
			timed(t, path, c.name+": all of "+kind, time.Second, func(f *trak.File) {
				if n, err := write(f, 1, query{Kind: kind}, io.Discard); err != nil || n == 0 {
					t.Errorf("%s: %d, %v", kind, n, err)
				}
			})
		}
		os.Remove(path) // the next file needs the room in the page cache
	}
}
