package history

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
	trak "github.com/desx/trak/go"
)

// everything reads every item of the lists by hand, in the file's order,
// with each item's turn counted from all the prompts' versions.
func everything(t *testing.T, f *trak.File, names []string) []Row {
	t.Helper()
	s, err := open(f, 1)
	if err != nil {
		t.Fatal(err)
	}
	s.ends = true
	var prompts []uint64
	for r := uint64(0); r < s.prompts.Len(); r++ {
		v, _ := version(s.prompts, r)
		prompts = append(prompts, v)
	}
	var cs []*cursor
	for _, name := range names {
		cs = append(cs, &cursor{s: s, list: name, hi: s.lists[name].Len()})
	}
	var rows []Row
	err = s.merge(cs, func(it item) (bool, error) {
		turn := 0
		for _, v := range prompts {
			if v < it.Version {
				turn++
			}
		}
		if it.List == "inbox" {
			turn++
		}
		if it.Turn != turn {
			t.Fatalf("%s: turn %d, counted %d", it.ID, it.Turn, turn)
		}
		if len(rows) > 0 && rows[len(rows)-1].Cells.Version >= it.Version {
			t.Fatalf("%s: out of order", it.ID)
		}
		rows = append(rows, row(it))
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func same(t *testing.T, what string, got, want []Row) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d rows, want %d", what, len(got), len(want))
	}
	for i := range got {
		if got[i].ID != want[i].ID || got[i].Cells != want[i].Cells {
			t.Fatalf("%s: row %d is %+v, want %+v", what, i, got[i], want[i])
		}
	}
}

// Any page of any lists, by offset, turn, version or search, is the slice
// of the whole merge that it says it is, in a file of interleaved sessions.
func TestPages(t *testing.T) {
	f := fresh(t, big(t, 200, 4, 200))
	for _, lists := range []string{"inbox", "inbox,agent", "replies,programs", "inbox,messages,replies,programs"} {
		all := everything(t, f, strings.Split(strings.ReplaceAll(lists, "agent", "messages"), ","))
		total := uint64(len(all))
		at := func(i uint64) []Row { return all[min(i, total):min(i+50, total)] }
		for o := int64(-60); o < int64(total)+10; o += 37 {
			p := get(t, f, fmt.Sprintf("session=1&lists=%s&offset=%d&limit=50", lists, o))
			want := min(uint64(max(o, 0)), total)
			if o < 0 {
				want = uint64(max(int64(total)+o, 0))
			}
			if p.Total != total || p.Offset != want {
				t.Fatalf("%s offset %d: total %d offset %d, want %d %d", lists, o, p.Total, p.Offset, total, want)
			}
			same(t, fmt.Sprintf("%s offset %d", lists, o), p.Rows, at(want))
		}
		for turn := 1; turn <= p0(t, f).Turns+2; turn += 23 {
			p := get(t, f, fmt.Sprintf("session=1&lists=%s&turn=%d&limit=50", lists, turn))
			first := uint64(0)
			for first < total && all[first].Cells.Turn < turn {
				first++
			}
			if p.Offset != first {
				t.Fatalf("%s turn %d: offset %d, want %d", lists, turn, p.Offset, first)
			}
			same(t, fmt.Sprintf("%s turn %d", lists, turn), p.Rows, at(first))
		}
		for _, i := range []uint64{0, total / 3, total - 1} {
			v := all[i].Cells.Version
			p := get(t, f, fmt.Sprintf("session=1&lists=%s&after=%d&limit=50", lists, v))
			if p.Offset != i+1 {
				t.Fatalf("%s after %d: offset %d, want %d", lists, v, p.Offset, i+1)
			}
			same(t, fmt.Sprintf("%s after %d", lists, v), p.Rows, at(i+1))
		}
		var found []Row
		for _, r := range all {
			if strings.Contains(strings.ToLower(r.Cells.Text+r.Cells.Output), "step 1") {
				found = append(found, r)
			}
		}
		p := get(t, f, "session=1&q=STEP+1&limit=1000&lists="+lists)
		same(t, lists+" q", p.Rows, found)
		if p.Total != uint64(len(found)) || len(found) == 0 {
			t.Fatalf("%s q: total %d, found %d", lists, p.Total, len(found))
		}
		p = get(t, f, "session=1&q=step+1&offset=-3&limit=2&lists="+lists)
		same(t, lists+" q, the last ones", p.Rows, found[len(found)-3:len(found)-1])
	}
}

func p0(t *testing.T, f *trak.File) *Page { return get(t, f, "session=1&limit=1") }

func TestHandler(t *testing.T) {
	f := small(t, true)
	srv := httptest.NewServer(Handler(f))
	defer srv.Close()
	for _, c := range []struct {
		query string
		code  int
	}{{"session=1", 200}, {"session=9", 404}, {"", 404}, {"session=1&lists=notes", 400}, {"session=x", 400}, {"session=1&q=a&turn=2", 400},
		{"session=1&text=all", 200}, {"session=9&text=all", 404}, {"session=1&text=notes", 400}, {"session=1&text=all&last=x", 400}} {
		r, err := http.Get(srv.URL + "/?" + c.query)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != c.code {
			t.Errorf("%s: %d, want %d", c.query, r.StatusCode, c.code)
		}
	}
	r, err := http.Post(srv.URL+"/?session=1", "text/plain", nil)
	if err == nil && r.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", r.StatusCode)
	}
	r, err = http.Get(srv.URL + "/?session=1&lists=inbox,programs")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var p struct {
		Total   int
		Columns []map[string]string
		Rows    []struct {
			ID    string
			Cells map[string]any
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		t.Fatal(err)
	}
	if p.Total != 8 || len(p.Rows) != 8 || len(p.Columns) != 4 || p.Rows[0].ID != "sessions.0.inbox.0" {
		t.Fatalf("%+v", p)
	}
	first, job := p.Rows[0].Cells, p.Rows[1].Cells
	if first["kind"] != "user" || first["text"] != "hello\nsecond line" || first["turn"] != 1.0 || first["source"] != "user" {
		t.Errorf("%v", first)
	}
	if job["kind"] != "script" || job["program"] != 1.0 || job["how"] != "exit code 0" || !strings.HasSuffix(job["output"].(string), ":\nhi\n") {
		t.Errorf("%v", job)
	}

	// text=KIND is the command's own lines.
	var want bytes.Buffer
	if _, err := write(f, 1, query{Kind: "user", Grep: "HELLO"}, &want); err != nil || want.Len() == 0 {
		t.Fatal(err, want.String())
	}
	r, err = http.Get(srv.URL + "/?session=1&text=user&grep=HELLO")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if string(got) != want.String() || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("text: %q, want %q", got, want.String())
	}
}

// The command's output reaches the program while it is still being read.
func TestStreaming(t *testing.T) {
	f := fresh(t, big(t, 2000, 0, 0))
	r, w := io.Pipe()
	done := make(chan int)
	go func() {
		done <- run(Options{File: func() *trak.File { return f }}, 1, []string{"all"}, w)
		w.Close()
	}()
	first, err := bufio.NewReader(r).ReadString('\n')
	if err != nil || !strings.HasPrefix(first, "1 2026-12-24T08:00:00Z user message 1 of the user:⏎please do step 1") {
		t.Fatalf("%q %v", first, err)
	}
	select {
	case <-done:
		t.Fatal("the command ended before its first line was read")
	default:
	}
	go io.Copy(io.Discard, r)
	if code := <-done; code != 0 {
		t.Fatal(code)
	}
}

// A real host: --session between its sessions, and a page that follows
// the record live as the host appends to it.
func TestLive(t *testing.T) {
	dir := t.TempDir()
	var h *host.Host
	file := func() *trak.File { return h.File().File }
	mine, others := Module(Options{File: file}), Module(Options{File: file, Others: true})
	var err error
	h, err = host.Open(host.Options{File: filepath.Join(dir, "record.trak"), Modules: []host.Module{mine},
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: backend.NewFake(), Runner: shell.Runner(shell.Options{Workdir: dir})}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	one, _ := h.Start("one")
	two, _ := h.Start("two")
	one.Send("user", "first words")
	two.Send("user", "other words")
	call := func(m host.Module, s *host.Session, args ...string) (string, int) {
		var b bytes.Buffer
		code := m.Commands["history"](host.Call{Session: s, Args: args, Out: &b})
		return b.String(), code
	}
	waitFor(t, func() bool { out, _ := call(mine, two, "user"); return strings.Contains(out, "other words") })
	if out, code := call(mine, two, "user", "--session", "1"); code != 1 || !strings.Contains(out, "only its own") {
		t.Errorf("%d %q", code, out)
	}
	if out, code := call(others, two, "user", "--session", "1"); code != 0 || !strings.HasSuffix(out, " user first words\n") {
		t.Errorf("%d %q", code, out)
	}

	srv := httptest.NewServer(Handler(h.File().File))
	defer srv.Close()
	p := getJSON(t, srv.URL+"/?session=1&lists=inbox")
	got := make(chan *Page)
	go func() {
		got <- getJSON(t, fmt.Sprintf("%s/?session=1&lists=inbox&after=%d&wait=10", srv.URL, p.Version))
	}()
	time.Sleep(100 * time.Millisecond)
	two.Send("user", "not this session's")
	one.Send("user", "later words")
	select {
	case p2 := <-got:
		if len(p2.Rows) != 1 || p2.Rows[0].Cells.Text != "later words" || p2.Offset != 1 || p2.Total != 2 {
			t.Errorf("%+v", p2)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the page did not follow the record")
	}
}

func getJSON(t *testing.T, url string) *Page {
	r, err := http.Get(url)
	if err != nil {
		t.Error(err)
		return nil
	}
	defer r.Body.Close()
	var p Page
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		t.Error(err)
	}
	return &p
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out")
		}
	}
}

// matches is what q finds, by hand: an item whose text holds it, in any
// case, or a program whose file, how it ended, or output does.
func matches(all []Row, q string) []Row {
	q = strings.ToLower(q)
	var out []Row
	for _, r := range all {
		c := r.Cells
		output := ""
		if _, rest, ok := strings.Cut(c.Output, "\n"); ok && c.How != "" {
			output = rest
		}
		if strings.Contains(strings.ToLower(c.Text+"\x00"+c.File+"\x00"+c.How+"\x00"+output), q) {
			out = append(out, r)
		}
	}
	return out
}

// A search with before= gives the newest matches, and its pages, each from
// the last one's version, are every match once, newest page first; the
// same as a search that counts them all.
func TestSearch(t *testing.T) {
	f := fresh(t, big(t, 300, 3, 300))
	for _, lists := range []string{"inbox,agent", "inbox,messages,replies,programs", "programs"} {
		all := everything(t, f, strings.Split(strings.ReplaceAll(lists, "agent", "messages"), ","))
		for _, q := range []string{"step 1", "OUTPUT of the JOB", "e", "exit code", "0 1", "notes at", "nobody wrote this"} {
			checkSearch(t, f, lists, all, q, 7)
		}
	}
}

// checkSearch asks for q's matches every way: counted, the last K with
// offset=-K, and by pages of before=, and checks each against matches.
func checkSearch(t *testing.T, f *trak.File, lists string, all []Row, q string, size int) {
	t.Helper()
	want := matches(all, q)
	what := lists + " " + q
	ask := "session=1&lists=" + lists + "&q=" + url.QueryEscape(q)
	p := get(t, f, ask+"&limit=1000")
	same(t, what+", all", p.Rows, want[:min(len(want), 1000)])
	if p.Total != uint64(len(want)) || p.More != (len(want) > 1000) {
		t.Fatalf("%s: total %d, more %v, want %d", what, p.Total, p.More, len(want))
	}
	// offset=-K up to limit is answered as before= is, with a count.
	for _, c := range []struct{ k, limit int }{{1, 1}, {size, size}, {size, 50}, {50, 50}, {size + 3, size}} {
		p := get(t, f, fmt.Sprintf("%s&offset=-%d&limit=%d", ask, c.k, c.limit))
		from := max(len(want)-c.k, 0)
		rows := want[from:min(from+c.limit, len(want))]
		same(t, fmt.Sprintf("%s, offset -%d limit %d", what, c.k, c.limit), p.Rows, rows)
		if p.Total != uint64(len(want)) || p.Offset != uint64(from) || p.More != (from+c.limit < len(want)) || p.Version != f.Latest().Version() {
			t.Fatalf("%s, offset -%d limit %d: total %d offset %d more %v version %d, want %d %d", what, c.k, c.limit,
				p.Total, p.Offset, p.More, p.Version, len(want), from)
		}
	}
	var got []Row
	before := 0
	for i := 0; ; i++ {
		p := get(t, f, fmt.Sprintf("%s&limit=%d&before=%d", ask, size, before))
		if p.Total != uint64(len(p.Rows)) || len(p.Rows) > size || p.More && len(p.Rows) != size {
			t.Fatalf("%s, page %d: total %d, %d rows, more %v", what, i, p.Total, len(p.Rows), p.More)
		}
		got = append(append([]Row{}, p.Rows...), got...)
		if !p.More {
			break
		}
		if p.Version != p.Rows[0].Cells.Version {
			t.Fatalf("%s: version %d, the first row's %d", what, p.Version, p.Rows[0].Cells.Version)
		}
		before = int(p.Version)
	}
	same(t, what+", by pages", got, want)
}

// What a search looks at: texts, not who sent a message or messaging's
// kind; a program by its output, in the program's place.
func TestSearchFields(t *testing.T) {
	f := small(t, true)
	lists := "&lists=inbox,messages,replies,programs"
	for q, want := range map[string]string{
		"program 1":  "",                                            // a post's source
		"line 00000": "sessions.0.programs.2 sessions.0.programs.3", // only in their outputs
		"MESSAGE":    "sessions.0.inbox.1",
		"bytes":      "", // the words output() adds
	} {
		for _, mode := range []string{"", "&before=0"} {
			p := get(t, f, "session=1&q="+url.QueryEscape(q)+lists+mode)
			var ids []string
			for _, r := range p.Rows {
				ids = append(ids, r.ID)
			}
			if strings.Join(ids, " ") != want {
				t.Errorf("%q%s: %v, want %q", q, mode, ids, want)
			}
		}
	}
	p := get(t, f, "session=1&q=line+00000&before=0"+lists)
	if c := p.Rows[0].Cells; c.Turn != 5 || c.Program != 3 {
		t.Errorf("%+v", c)
	}
	for _, bad := range []string{"session=1&before=0", "session=1&q=a&before=0&offset=3", "session=1&q=a&before=x"} {
		q, _ := url.ParseQuery(bad)
		if _, err := serve(context.Background(), f, q.Get, nil); !errors.Is(err, errAsk) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
