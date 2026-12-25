package history

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/desx/bittle/messaging"
	trak "github.com/desx/trak/go"
)

// A page that follows with after= and its version skips nothing, also when
// limit cut it, and says when it did. (A hostile review's probe.)
func TestFollowSkipsNothing(t *testing.T) {
	f := fresh(t, big(t, 200, 2, 50))
	all := everything(t, f, []string{"inbox", "messages"})
	var got []Row
	v := all[0].Cells.Version - 1
	for i := 0; ; i++ {
		p := get(t, f, fmt.Sprintf("session=1&lists=inbox,agent&after=%d&limit=7", v))
		got = append(got, p.Rows...)
		if p.More != (len(got) < len(all)) || p.More && p.Version != p.Rows[len(p.Rows)-1].Cells.Version {
			t.Fatalf("page %d: more %v, version %d, %d of %d rows", i, p.More, p.Version, len(got), len(all))
		}
		if !p.More {
			if p.Version != f.Latest().Version() {
				t.Errorf("the last page's version is %d, the file's %d", p.Version, f.Latest().Version())
			}
			break
		}
		v = p.Version
	}
	same(t, "followed", got, all)
	if p := get(t, f, "session=1&lists=inbox&offset=0&limit=5"); !p.More {
		t.Error("an offset page cut by limit: more is false")
	}
}

// A search from the end keeps a bounded window, and the most negative
// offset neither overflows nor keeps every match. (A probe.)
func TestSearchFromTheEnd(t *testing.T) {
	f := fresh(t, big(t, 2000, 0, 0))
	all := everything(t, f, []string{"inbox", "messages", "replies", "programs"})
	var found []Row
	for _, r := range all {
		if strings.Contains(strings.ToLower(r.Cells.Text+r.Cells.Output), "e") {
			found = append(found, r)
		}
	}
	lists := "&lists=inbox,messages,replies,programs"
	p := get(t, f, "session=1&q=e&offset=-3&limit=5"+lists)
	same(t, "the last 3", p.Rows, found[len(found)-3:])
	if p.Offset != uint64(len(found)-3) || p.More {
		t.Errorf("offset %d more %v", p.Offset, p.More)
	}
	// The first of trak's Searches fills the file's caches, about 15 MB that
	// the file keeps; offset=-3 above is a scan now, so one is made here,
	// and what is measured is the searches' own garbage and what they keep.
	get(t, f, "session=1&q=e&limit=1"+lists)
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	for _, o := range []string{"-9000000000000000000", "-9223372036854775808"} {
		p = get(t, f, "session=1&q=e&limit=1&offset="+o+lists)
		if p.Offset != 0 || len(p.Rows) != 1 || p.Total != uint64(len(found)) || p.Rows[0].ID != found[0].ID {
			t.Errorf("offset %s: offset %d, %d rows, total %d", o, p.Offset, len(p.Rows), p.Total)
		}
	}
	runtime.GC() // what the searches keep, not their garbage, which depends on when a collection ran
	runtime.ReadMemStats(&b)
	if grew := int64(b.HeapAlloc) - int64(a.HeapAlloc); grew > 32<<20 {
		t.Errorf("the heap grew by %d MB", grew>>20)
	}
}

// messaging's kind and watchdog flag are cells of a message's row, with its
// program.
func TestMessageCells(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.trak")
	g := newGen(t, path, messaging.Module())
	s := g.start("m", true)
	s.user("hi")
	s.prompt("operational", "user: hi")
	s.reply("run", "bittle start 1 go")
	s.add("messages", messaging.Message{Who: "agent", Kind: "start", Text: "go", Program: 1, Prompt: 1})
	s.add("messages", messaging.Message{Who: "agent", Kind: "chat", Text: "half", Program: 2, Prompt: 2, Watchdog: true})
	f := fresh(t, path)
	p := get(t, f, "session=1&lists=agent")
	if len(p.Rows) != 2 {
		t.Fatalf("%+v", p)
	}
	if c := p.Rows[0].Cells; c.Kind != "agent" || c.Message != "start" || c.Watchdog || c.Program != 1 {
		t.Errorf("start: %+v", c)
	}
	if c := p.Rows[1].Cells; c.Message != "chat" || !c.Watchdog || c.Program != 2 {
		t.Errorf("chat: %+v", c)
	}
}

// Errors are JSON; waiters past the cap get 503, and a waiter is not woken
// to read its page again by another session's appends.
func TestErrorsAndWaiters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.trak")
	g := newGen(t, path)
	one, two := g.start("one", false), g.start("two", false)
	one.user("first")
	f := fresh(t, path)
	srv := httptest.NewServer(Options{File: func() *trak.File { return f }, Waiters: 2}.Handler())
	defer srv.Close()
	r, err := http.Get(srv.URL + "/?session=9")
	if err != nil {
		t.Fatal(err)
	}
	var e struct{ Error string }
	if json.NewDecoder(r.Body).Decode(&e); r.StatusCode != 404 || !strings.Contains(e.Error, "no such session") {
		t.Errorf("%d %+v", r.StatusCode, e)
	}
	r.Body.Close()

	v := f.Latest().Version()
	wait := fmt.Sprintf("%s/?session=1&lists=inbox&after=%d&wait=5", srv.URL, v)
	got := make(chan *Page, 2)
	for i := 0; i < 2; i++ {
		go func() { got <- getJSON(t, wait) }()
	}
	time.Sleep(200 * time.Millisecond)
	r, err = http.Get(wait)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != 503 || r.Header.Get("Retry-After") == "" {
		t.Errorf("a third waiter: %d %v", r.StatusCode, r.Header)
	}
	first := get(t, f, "session=1&lists=inbox").Rows[0].Cells.Version
	if p := getJSON(t, fmt.Sprintf("%s/?session=1&lists=inbox&after=%d&wait=5", srv.URL, first-1)); len(p.Rows) != 1 {
		t.Errorf("a request with rows at once waits for no place: %+v", p)
	}
	two.user("not one's")
	time.Sleep(100 * time.Millisecond)
	select {
	case p := <-got:
		t.Fatalf("woke for another session: %+v", p)
	default:
	}
	one.user("second")
	for i := 0; i < 2; i++ {
		select {
		case p := <-got:
			if len(p.Rows) != 1 || p.Rows[0].Cells.Text != "second" {
				t.Errorf("%+v", p)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("a waiter did not follow")
		}
	}
}
