package history

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	trak "github.com/desx/trak/go"
)

// Case is folded for every letter, as strings.ToLower does: a query with
// ASCII enough is looked for by its longest ASCII run and checked, one with
// too little is a scan of the lists.
func TestSearchAnyCase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "case.trak")
	g := newGen(t, path)
	s := g.start("case", false)
	for _, text := range []string{"Été à Paris", "voyage à Lyon, puis Paris", "ÉTÉ indien", "Καλημέρα κόσμε",
		"ΚΑΛΗΜΈΡΑ", "Привет мир", "Привет world", "plain ascii été"} {
		s.user(text)
		s.prompt("operational", "user: "+text)
		s.reply("run", "echo "+text)
	}
	s.program("job", "make", "résumé: tout est TERMINÉ\n")
	f := fresh(t, path)
	lists := "inbox,replies,programs"
	all := everything(t, f, strings.Split(lists, ","))
	for q, n := range map[string]int{
		"été": 6, "ÉTÉ": 6, "Été": 6, "à paris": 2, "À PARIS": 2, "paris été": 0, // a run, checked
		"καλημέρα": 4, "ΚΑΛΗΜΈΡΑ": 4, "ПРИВЕТ": 4, "привет WORLD": 2, "мир": 2,
		"résumé": 1, "terminé": 1, "TOUT EST TERMINÉ": 1, "ascii ÉTÉ": 2, "ÉTÉ X": 0,
	} {
		if got := len(matches(all, q)); got != n {
			t.Fatalf("%q: matches %d by hand, want %d", q, got, n)
		}
		checkSearch(t, f, lists, all, q, 2)
		checkSearch(t, f, "inbox", everything(t, f, []string{"inbox"}), q, 1)
	}
	if ascii("ÉTÉ à Paris") != " Paris" || ascii("été") != "t" || ascii("abc") != "abc" || ascii("") != "" {
		t.Error("ascii")
	}
}

// Pages of before= read after appends between them are each the newest
// matches before the last page's version, in the file as it is now: an
// older program whose output came in between is among them, a newer match
// is not.
func TestSearchAppendsBetweenPages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.trak")
	g := newGen(t, path)
	s := g.start("p", false)
	s.add("programs", map[string]any{"kind": "job", "text": "slow"}) // ends much later
	s.programs++
	for i := 0; i < 6; i++ {
		s.user(fmt.Sprintf("needle %d", i))
	}
	lists := "&lists=inbox,programs&limit=3"
	p1 := get(t, fresh(t, path), "session=1&q=needle&before=0"+lists)
	if !p1.More || len(p1.Rows) != 3 || p1.Rows[0].Cells.Text != "needle 3" {
		t.Fatalf("%+v", p1)
	}
	s.add("programs.0.output", "/tmp/x")
	s.add("programs.0.end", map[string]any{"how": "exit code 0", "code": 0, "seconds": 1, "bytes": 7, "head": "needle!", "tail": ""})
	s.user("needle new")
	f := fresh(t, path)
	want := matches(everything(t, f, []string{"inbox", "programs"}), "needle")
	var older []Row
	for _, r := range want {
		if r.Cells.Version < p1.Version {
			older = append(older, r)
		}
	}
	p2 := get(t, f, fmt.Sprintf("session=1&q=needle&before=%d", p1.Version)+lists)
	same(t, "page 2", p2.Rows, older[len(older)-3:])
	if !p2.More {
		t.Errorf("page 2: %+v", p2)
	}
	p3 := get(t, f, fmt.Sprintf("session=1&q=needle&before=%d", p2.Version)+lists)
	same(t, "page 3", p3.Rows, older[:len(older)-3])
	if p3.More || len(p3.Rows) != 1 || p3.Rows[0].ID != "sessions.0.programs.0" {
		t.Errorf("page 3: %+v", p3)
	}
}

// countdown is a context whose Err is Canceled after n calls.
type countdown struct {
	context.Context
	n atomic.Int64
}

func (c *countdown) Err() error {
	if c.n.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

// A request cancelled, before or during its search, ends with the
// context's error, by each way a search reads.
func TestSearchCancelled(t *testing.T) {
	f := fresh(t, big(t, 300, 0, 0))
	done, cancel := context.WithCancel(context.Background())
	cancel()
	for _, q := range []string{"step 1", "step 1 é", "été"} {
		for _, mode := range []string{"", "&before=0", "&offset=-50&limit=50"} {
			ask, _ := url.ParseQuery("session=1&lists=inbox,agent,programs,replies&q=" + url.QueryEscape(q) + mode)
			if _, err := serve(done, f, ask.Get, nil); !errors.Is(err, context.Canceled) {
				t.Errorf("%q%s, cancelled: %v", q, mode, err)
			}
		}
	}
	ask, _ := url.ParseQuery("session=1&lists=inbox,agent,programs,replies&q=été")
	c := &countdown{Context: context.Background()}
	c.n.Store(2)
	if _, err := serve(c, f, ask.Get, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a scan cancelled as it reads: %v", err)
	}
}

// Past Options.Searches searches at once, a search gets 503 with
// Retry-After; other pages are answered, and the place comes back.
func TestSearches(t *testing.T) {
	f := small(t, false)
	entered, release := make(chan bool), make(chan bool)
	var calls atomic.Int64
	srv := httptest.NewServer(Options{Searches: 1, File: func() *trak.File {
		if calls.Add(1) == 1 { // the first search holds its place
			entered <- true
			<-release
		}
		return f
	}}.Handler())
	defer srv.Close()
	first := make(chan int)
	go func() {
		r, err := http.Get(srv.URL + "/?session=1&q=hello")
		if err != nil {
			first <- 0
			return
		}
		r.Body.Close()
		first <- r.StatusCode
	}()
	<-entered
	code := func(query string) (int, string) {
		r, err := http.Get(srv.URL + "/?" + query)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode, r.Header.Get("Retry-After")
	}
	if c, after := code("session=1&q=hello&before=0"); c != 503 || after == "" {
		t.Errorf("a second search: %d, Retry-After %q", c, after)
	}
	if c, _ := code("session=1"); c != 200 {
		t.Errorf("a page beside a search: %d", c)
	}
	close(release)
	if c := <-first; c != 200 {
		t.Errorf("the first search: %d", c)
	}
	if c, _ := code("session=1&q=hello"); c != 200 {
		t.Errorf("a search after: %d", c)
	}
}
