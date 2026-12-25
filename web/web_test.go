//go:build unix

package web

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
)

type rig struct {
	t    *testing.T
	dir  string
	h    *host.Host
	w    *Web
	srv  *httptest.Server
	fake *backend.Fake
}

// open starts a host on dir's record with the fake's script, and web over it.
func open(t *testing.T, dir string, steps ...string) *rig {
	t.Helper()
	return openIn(t, dir, "", Options{}, steps...)
}

// openIn is open with the runner's folder below dir, and web's options.
func openIn(t *testing.T, dir, folder string, o Options, steps ...string) *rig {
	t.Helper()
	fake := backend.Replies(steps...)
	h, err := host.Open(host.Options{
		File:    filepath.Join(dir, "record.trak"),
		Modules: []host.Module{Module()},
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: fake, Runner: shell.Runner(shell.Options{Workdir: dir, Folder: folder})}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	o.Beat = 100 * time.Millisecond
	w := New(h, o)
	r := &rig{t, dir, h, w, httptest.NewServer(w), fake}
	t.Cleanup(r.close)
	return r
}

func (r *rig) close() {
	r.srv.CloseClientConnections()
	r.srv.Close()
	r.w.Close()
	r.fake.Close()
	r.h.Close()
}

// do sends a request; a POST gets X-Bittle unless bare.
func (r *rig) do(method, path, body string, bare bool) (int, string, http.Header) {
	r.t.Helper()
	req, _ := http.NewRequest(method, r.srv.URL+path, strings.NewReader(body))
	if method == "POST" && !bare {
		req.Header.Set("X-Bittle", "1")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

func (r *rig) post(path, body string) Session {
	r.t.Helper()
	code, b, _ := r.do("POST", path, body, false)
	var s Session
	if code/100 != 2 || json.Unmarshal([]byte(b), &s) != nil {
		r.t.Fatalf("POST %s %s: %d %s", path, body, code, b)
	}
	return s
}

func (r *rig) session(n int) Session {
	r.t.Helper()
	code, b, _ := r.do("GET", fmt.Sprintf("/sessions/%d", n), "", false)
	var s Session
	if code != 200 || json.Unmarshal([]byte(b), &s) != nil {
		r.t.Fatalf("GET session %d: %d %s", n, code, b)
	}
	return s
}

// wait polls until ok, for at most 10 s.
func (r *rig) wait(what string, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("waited in vain for %s", what)
		}
	}
}

type page struct {
	Total   int
	Columns []struct{ Name string }
	Rows    []struct {
		ID    string
		Cells map[string]any
	}
}

func (r *rig) page(query string) (p page) {
	r.t.Helper()
	code, b, _ := r.do("GET", "/sessions?"+query, "", false)
	if code != 200 || json.Unmarshal([]byte(b), &p) != nil {
		r.t.Fatalf("GET sessions?%s: %d %s", query, code, b)
	}
	return p
}

func names(p page) string {
	var out []string
	for _, row := range p.Rows {
		out = append(out, row.Cells["name"].(string))
	}
	return strings.Join(out, ",")
}

func TestPagesSortSearchAndTheLists(t *testing.T) {
	dir := t.TempDir()
	r := open(t, dir)
	r.post("/sessions", `{"name":"beta","folder":"work/a"}`)
	r.post("/sessions", `{"name":"alpha"}`)
	r.post("/sessions", `{"name":"gamma","folder":"/work/"}`)

	p := r.page("")
	if p.Total != 3 || names(p) != "beta,alpha,gamma" || len(p.Columns) != 6 || p.Rows[0].ID != "1" {
		t.Fatalf("first page: %+v", p)
	}
	for q, want := range map[string]string{
		"sort=name": "alpha,beta,gamma", "sort=-n": "gamma,alpha,beta", "sort=-folder": "beta,gamma,alpha",
		"q=ALP": "alpha", "q=work": "beta,gamma", "folder=work": "beta,gamma", "folder=work/a": "beta",
		"offset=1&limit=1": "alpha", "offset=9": "", "limit=-4": "beta,alpha,gamma",
	} {
		if got := names(r.page(q)); got != want {
			t.Errorf("%s: %q, want %q", q, got, want)
		}
	}
	if p := r.page("offset=1&limit=1"); p.Total != 3 {
		t.Errorf("a page's total is the query's: %d", p.Total)
	}

	if s := r.post("/sessions/2/rename", `{"name":"  first  "}`); s.Name != "first" {
		t.Errorf("rename: %+v", s)
	}
	r.post("/sessions/2/move", `{"folder":"home"}`)
	r.post("/sessions/1/hide", `{"hidden":true}`)
	if got := names(r.page("")); got != "first,gamma" {
		t.Errorf("hidden left out: %q", got)
	}
	if p := r.page("hidden=1&sort=-hidden"); names(p) != "beta,first,gamma" || p.Rows[0].Cells["hidden"] != "hidden" {
		t.Errorf("hidden=1: %+v", p)
	}
	for _, bad := range []string{`{"name":""}`, `{"name":"a\nb"}`, `nope`, `{"name":"` + strings.Repeat("x", 201) + `"}`} {
		if code, _, _ := r.do("POST", "/sessions/2/rename", bad, false); code != 400 {
			t.Errorf("rename %s: %d", bad, code)
		}
	}
	if code, _, _ := r.do("POST", "/sessions/9/stop", "", false); code != 404 {
		t.Errorf("no session 9: %d", code)
	}

	// Kept in the record: a new host and web read them back.
	r.close()
	r = open(t, dir)
	if s := r.session(2); s.Name != "first" || s.Folder != "home" || s.Hidden || s.State != "idle" || s.Since == 0 {
		t.Errorf("after a restart: %+v", s)
	}
	if !r.session(1).Hidden || r.session(3).Folder != "work" {
		t.Errorf("after a restart: %+v %+v", r.session(1), r.session(3))
	}
}

func TestPostsNeedTheHeader(t *testing.T) {
	r := open(t, t.TempDir())
	for _, path := range []string{"/sessions", "/sessions/1/send", "/sessions/1/stop", "/sessions/1/rename", "/sessions/1/hide", "/sessions/1/move"} {
		if code, _, _ := r.do("POST", path, `{"name":"x","text":"hi"}`, true); code != 403 {
			t.Errorf("%s without X-Bittle: %d", path, code)
		}
	}
	if code, _, _ := r.do("GET", "/sessions/1/stop", "", false); code != 405 {
		t.Errorf("GET stop: %d", code)
	}
	if len(r.h.Sessions()) != 0 {
		t.Error("a session was made without the header")
	}
}

// stream reads an event stream into a channel of its events.
type event struct {
	Name, ID string
	Data     map[string]any
}

func (r *rig) stream(last string) (<-chan event, func()) {
	r.t.Helper()
	req, _ := http.NewRequest("GET", r.srv.URL+"/events", nil)
	if last != "" {
		req.Header.Set("Last-Event-ID", last)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		r.t.Fatalf("events: %v %v", err, res)
	}
	ch := make(chan event, 1000)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(res.Body)
		ev := event{Name: "message"}
		for sc.Scan() {
			line := sc.Text()
			switch k, v, _ := strings.Cut(line, ": "); k {
			case "event":
				ev.Name = v
			case "id":
				ev.ID = v
			case "data":
				json.Unmarshal([]byte(v), &ev.Data)
			case "":
				ch <- ev
				ev = event{Name: "message"}
			}
		}
	}()
	return ch, func() { res.Body.Close() }
}

// next waits for the event that ok takes, skipping others and beats.
func next(t *testing.T, ch <-chan event, what string, ok func(e event) bool) event {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case e, open := <-ch:
			if !open {
				t.Fatalf("the stream ended before %s", what)
			}
			if ok(e) {
				return e
			}
		case <-timeout:
			t.Fatalf("no %s", what)
		}
	}
}

func state(s string) func(event) bool {
	return func(e event) bool { return e.Data["kind"] == "state" && e.Data["text"] == s }
}

func TestSendStateAndStop(t *testing.T) {
	r := open(t, t.TempDir(), "echo hi; bittle done ok", "sleep 30")
	ch, stop := r.stream("")
	defer stop()
	if e := <-ch; e.Name != "hello" || e.Data["resumed"] != false || e.Data["beat"] != 100.0 {
		t.Fatalf("hello: %+v", e)
	}
	r.post("/sessions", `{"name":"one","text":"say hi"}`)
	next(t, ch, "running", state("running"))
	next(t, ch, "done", func(e event) bool { return e.Data["kind"] == "done" && e.Data["text"] == "ok" })
	next(t, ch, "idle", state("idle"))
	next(t, ch, "a beat", func(e event) bool { return e.Name == "beat" })

	if code, b, _ := r.do("POST", "/sessions/1/send", `{"text":"  "}`, false); code != 400 {
		t.Errorf("an empty message: %d %s", code, b)
	}
	r.post("/sessions/1/send", `{"text":"sleep now"}`)
	next(t, ch, "running again", state("running"))
	r.wait("the program in the status", func() bool { s := r.session(1); return s.Program == 2 && s.Doing == "sleep 30" })
	r.post("/sessions/1/stop", "")
	next(t, ch, "idle after stop", state("idle"))
	if s := r.session(1); s.Program != 0 || time.Since(time.UnixMilli(s.Since)) > 5*time.Second {
		t.Errorf("after stop: %+v", s)
	}
}

func TestStreamResumesAndStartsOver(t *testing.T) {
	r := open(t, t.TempDir())
	ch, stop := r.stream("")
	<-ch
	r.post("/sessions", `{"name":"a"}`)
	first := next(t, ch, "an event", func(e event) bool { return e.ID != "" })
	stop()
	parts := strings.Split(first.ID, "-")
	if len(parts) != 3 || parts[2] == "0" || parts[2] != fmt.Sprint(first.Data["version"]) {
		t.Fatalf("an id without the event's version: %q %v", first.ID, first.Data)
	}
	r.post("/sessions/1/move", `{"folder":"f"}`)
	r.post("/sessions/1/hide", `{"hidden":true}`)

	// Back with the last id: what came meanwhile, then live. An id without
	// a version, as before, resumes too.
	for _, id := range []string{first.ID, parts[0] + "-" + parts[1]} {
		ch, stop = r.stream(id)
		if e := <-ch; e.Data["resumed"] != true {
			t.Fatalf("resume from %s: %+v", id, e)
		}
		next(t, ch, "the move", func(e event) bool { return e.Data["kind"] == "web_folder" })
		next(t, ch, "the hide", func(e event) bool { return e.Data["kind"] == "web_hidden" })
		stop()
	}

	for _, id := range []string{"old-1", "garbage", r.w.hub.epoch + "-99999"} {
		ch, stop = r.stream(id)
		if e := <-ch; e.Data["resumed"] != false {
			t.Errorf("%s resumed: %+v", id, e)
		}
		stop()
	}

	// The host cut web off: every stream ends, and an old id can't resume.
	ch, stop = r.stream("")
	defer stop()
	<-ch
	r.w.hub.event(host.Event{Kind: "lost"})
	for range ch {
	}
	ch2, stop2 := r.stream(first.ID)
	defer stop2()
	if e := <-ch2; e.Data["resumed"] != false || fmt.Sprint(e.Data["version"]) != parts[2] {
		t.Fatalf("resumed across a cut, or without the id's version: %+v", e)
	}
	r.post("/sessions/1/rename", `{"name":"b"}`)
	next(t, ch2, "an event after the cut", func(e event) bool { return e.Data["kind"] == "web_name" })
	if s := r.session(1); s.Name != "b" || s.Folder != "f" {
		t.Errorf("read again after the cut: %+v", s)
	}

	// A listener that falls behind is cut off; it comes back with its id.
	c, _, _, _ := r.w.hub.join("")
	for i := 0; i <= queue; i++ {
		r.w.hub.event(host.Event{Kind: "test"})
	}
	select {
	case <-c.cut:
	default:
		t.Error("a listener behind by more than its queue is still on")
	}
	r.w.hub.leave(c)

	// Close ends the streams.
	r.w.Close()
	for range ch2 {
	}
}

func TestOutput(t *testing.T) {
	r := open(t, t.TempDir(),
		"for i in 1 2 3 4 5; do echo line$i; sleep 0.2; done; bittle done",
		"head -c 5000000 /dev/zero | tr '\\0' a; bittle done")
	ch, stop := r.stream("")
	defer stop()
	r.post("/sessions", `{"name":"o","text":"go"}`)
	next(t, ch, "the program", func(e event) bool { return e.Data["kind"] == "programs.0.output" })

	// Running: it streams from the offset until the program ends; a later
	// request gets what the file has first.
	later := make(chan string)
	go func() {
		time.Sleep(500 * time.Millisecond)
		res, err := http.Get(r.srv.URL + "/sessions/1/programs/1/output")
		if err != nil {
			later <- err.Error()
			return
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		later <- res.Header.Get("X-Bittle-Running") + string(b)
	}()
	res, err := http.Get(r.srv.URL + "/sessions/1/programs/1/output?offset=2")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.Header.Get("X-Bittle-Running") != "1" || res.Header.Get("X-Bittle-Offset") != "2" ||
		string(b) != "ne1\nline2\nline3\nline4\nline5\n" {
		t.Fatalf("live: %v %q", res.Header, b)
	}
	if got := <-later; got != "1line1\nline2\nline3\nline4\nline5\n" {
		t.Errorf("file, then live: %q", got)
	}
	next(t, ch, "idle", state("idle"))

	// Ended: a range of the file.
	code, body, hd := r.do("GET", "/sessions/1/programs/1/output?offset=6&limit=5", "", false)
	if code != 200 || body != "line2" || hd.Get("X-Bittle-Running") != "0" || hd.Get("X-Bittle-Size") != "30" {
		t.Errorf("range: %d %q %v", code, body, hd)
	}
	if _, body, hd := r.do("GET", "/sessions/1/programs/1/output?offset=99", "", false); body != "" || hd.Get("X-Bittle-Offset") != "30" {
		t.Errorf("past the end: %q %v", body, hd)
	}
	for _, path := range []string{"/sessions/1/programs/7/output", "/sessions/1/programs/0/output", "/sessions/4/programs/1/output"} {
		if code, _, _ := r.do("GET", path, "", false); code != 404 {
			t.Errorf("%s: %d", path, code)
		}
	}

	// Bounded: one answer holds at most 4 MiB, a stream too.
	r.post("/sessions/1/send", `{"text":"more"}`)
	next(t, ch, "the second program", func(e event) bool { return e.Data["kind"] == "programs.1.output" })
	res, err = http.Get(r.srv.URL + "/sessions/1/programs/2/output?limit=99999999")
	if err != nil {
		t.Fatal(err)
	}
	n, _ := io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if n > maxOut {
		t.Errorf("a stream of %d bytes", n)
	}
	next(t, ch, "idle", state("idle"))
	code, body, _ = r.do("GET", "/sessions/1/programs/2/output?limit=99999999", "", false)
	if code != 200 || len(body) != maxOut || strings.Trim(body, "a") != "" {
		t.Errorf("a range of %d bytes", len(body))
	}
	if _, body, _ = r.do("GET", "/sessions/1/programs/2/output", "", false); len(body) != pageOut {
		t.Errorf("the default range is %d bytes", len(body))
	}
}

// The output file is in the program's folder, which the program can change:
// web serves no link, never waits on a FIFO, and takes an ended program's
// size from its record. (A hostile review's probe.)
func TestOutputFileTheProgramChanged(t *testing.T) {
	r := open(t, t.TempDir(),
		"echo original; bittle done",
		"echo two; bittle done",
		"echo three; bittle done",
		`f=$(find . -path '*out/1.txt'); rm "$f"; ln -s /etc/hostname "$f"
f=$(find . -path '*out/2.txt'); rm "$f"; mkfifo "$f"
f=$(find . -path '*out/3.txt'); echo more >> "$f"; bittle done`)
	ch, stop := r.stream("")
	defer stop()
	r.post("/sessions", `{"name":"o","text":"go"}`)
	for i, text := range []string{"two", "three", "tamper"} {
		next(t, ch, "idle", state("idle"))
		r.post("/sessions/1/send", fmt.Sprintf(`{"text":%q}`, text))
		next(t, ch, fmt.Sprint("program ", i+2), func(e event) bool { return e.Data["kind"] == fmt.Sprintf("programs.%d.end", i+1) })
	}
	next(t, ch, "idle", state("idle"))

	if code, body, _ := r.do("GET", "/sessions/1/programs/1/output", "", false); code != 404 || strings.Contains(body, "original") {
		t.Errorf("a link: %d %q", code, body)
	}
	c := &http.Client{Timeout: 2 * time.Second}
	for i := 0; i < 5; i++ {
		res, err := c.Get(r.srv.URL + "/sessions/1/programs/2/output")
		if err != nil {
			t.Fatalf("a FIFO holds the request: %v", err)
		}
		res.Body.Close()
		if res.StatusCode != 404 {
			t.Errorf("a FIFO: %d", res.StatusCode)
		}
	}
	code, body, hd := r.do("GET", "/sessions/1/programs/3/output", "", false)
	if code != 200 || body != "three\n" || hd.Get("X-Bittle-Size") != "6" {
		t.Errorf("a file that grew after its end: %d %q %v", code, body, hd)
	}
}

// The output file is the one the runner made: not a hard link to another
// of this user's files, nor a file moved over it after web saw it. And a
// remote session's file is never opened here; its running output still
// streams from the host.
func TestOutputFileIsTheOneItStartedWith(t *testing.T) {
	r := open(t, t.TempDir(),
		"echo one; bittle done",
		`f=$(find . -path '*out/1.txt'); echo MINE > mine.txt; rm "$f"; ln mine.txt "$f"; bittle done`,
		"echo three; bittle done",
		`f=$(find . -path '*out/3.txt'); echo OTHER > o.txt; mv o.txt "$f"; bittle done`,
		"echo five; bittle done",
		"for i in 1 2 3 4 5; do echo l$i; sleep 0.2; done; bittle done")
	ch, stop := r.stream("")
	defer stop()
	r.post("/sessions", `{"name":"o","text":"go"}`)
	for i := 1; i <= 4; i++ {
		next(t, ch, "idle", state("idle"))
		r.post("/sessions/1/send", fmt.Sprintf(`{"text":"%d"}`, i))
		next(t, ch, fmt.Sprint("program ", i+1), func(e event) bool { return e.Data["kind"] == fmt.Sprintf("programs.%d.end", i) })
	}
	next(t, ch, "idle", state("idle"))
	for _, c := range []struct {
		p    int
		code int
		body string
	}{{1, 404, "another name"}, {3, 404, "not the file the program started with"}, {5, 200, "five\n"}} {
		code, body, _ := r.do("GET", fmt.Sprintf("/sessions/1/programs/%d/output", c.p), "", false)
		if code != c.code || !strings.Contains(body, c.body) || strings.Contains(body, "MINE") || strings.Contains(body, "OTHER") {
			t.Errorf("program %d: %d %q", c.p, code, body)
		}
	}

	rw := New(r.h, Options{Remote: func(*host.Session) bool { return true }})
	defer rw.Close()
	remote := httptest.NewServer(rw)
	defer remote.Close()
	res, err := http.Get(remote.URL + "/sessions/1/programs/5/output")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 404 || !strings.Contains(string(b), "far end") {
		t.Errorf("remote, ended: %d %q", res.StatusCode, b)
	}
	r.post("/sessions/1/send", `{"text":"live"}`)
	next(t, ch, "program 6", func(e event) bool { return e.Data["kind"] == "programs.5.output" })
	res, err = http.Get(remote.URL + "/sessions/1/programs/6/output")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if res.Header.Get("X-Bittle-Running") != "1" || !strings.HasSuffix(string(b), "l5\n") {
		t.Errorf("remote, running: %v %q", res.Header, b)
	}
}

// Renames at once leave web showing what the record says last.
func TestWritesAtOnce(t *testing.T) {
	r := open(t, t.TempDir())
	r.post("/sessions", `{"name":"a"}`)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.post("/sessions/1/rename", fmt.Sprintf(`{"name":"n%d"}`, i))
			r.post("/sessions/1/move", fmt.Sprintf(`{"folder":"f%d"}`, i))
		}()
	}
	wg.Wait()
	got := r.session(1)
	fresh := New(r.h, Options{}) // reads the record anew
	defer fresh.Close()
	if want := fresh.status(r.h.Session(1)); got.Name != want.Name || got.Folder != want.Folder {
		t.Errorf("web shows %q in %q, the record says %q in %q", got.Name, got.Folder, want.Name, want.Folder)
	}
}

// A session's program is its job, not the watchdog program that looks at
// it, and web finds it again after the host cut it off.
func TestRunningIsTheJob(t *testing.T) {
	dir := t.TempDir()
	fake := backend.Replies("sleep 3; bittle done", "sleep 1; bittle ok", "bittle ok", "bittle ok", "bittle ok")
	h, err := host.Open(host.Options{File: filepath.Join(dir, "record.trak"), Modules: []host.Module{Module()},
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: fake, Runner: shell.Runner(shell.Options{Workdir: dir}),
				Limits: host.Limits{Watchdog: 300 * time.Millisecond, WatchdogMin: 100 * time.Millisecond}}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	w := New(h, Options{Beat: 100 * time.Millisecond})
	r := &rig{t, dir, h, w, httptest.NewServer(w), fake}
	t.Cleanup(r.close)
	ch, stop := r.stream("")
	defer stop()
	r.post("/sessions", `{"name":"w","text":"go"}`)
	next(t, ch, "the watchdog program", func(e event) bool { return e.Data["kind"] == "programs" && e.Data["program"] == 2.0 })
	if s := r.session(1); s.Program != 1 || s.Doing != "sleep 3; bittle done" {
		t.Errorf("while the watchdog program runs: %+v", s)
	}
	r.w.hub.event(host.Event{Kind: "lost"})
	if s := r.session(1); s.Program != 1 {
		t.Errorf("after the host cut web off: %+v", s)
	}
	r.wait("the end", func() bool { return r.session(1).Program == 0 })
}

// get answers a GET to srv, at most 2 s.
func get(t *testing.T, srv *httptest.Server, path string) (int, string) {
	t.Helper()
	res, err := (&http.Client{Timeout: 2 * time.Second}).Get(srv.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// A folder on the way to the output file that the program swapped for a
// link is refused, by this web and by one that knew nothing of the file
// before (a restart): the path is gone through one name at a time below
// the working folder.
func TestOutputThroughALinkedFolder(t *testing.T) {
	for _, c := range []struct{ folder, swap, file string }{
		{"", ".bittle/s1/out", "1.txt"}, // no Folder: the runner's default, the session's own
		{".bittle/s1", ".bittle/s1/out", "1.txt"},
		{".bittle/s1", ".bittle/s1", "out/1.txt"},
		{".bittle/s1", ".bittle", "s1/out/1.txt"},
	} {
		t.Run(c.swap, func(t *testing.T) {
			r := openIn(t, t.TempDir(), c.folder, Options{},
				"echo one; bittle done",
				fmt.Sprintf(`d=%s; mkdir evil; cp -R "$d/." evil/; echo SECRET > evil/%s; mv "$d" "$d.real"; ln -s "$PWD/evil" "$d"`, c.swap, c.file))
			ch, stop := r.stream("")
			defer stop()
			r.post("/sessions", `{"name":"o","text":"go"}`)
			next(t, ch, "idle", state("idle"))
			r.post("/sessions/1/send", `{"text":"swap"}`)
			next(t, ch, "the swap", func(e event) bool { return e.Data["kind"] == "programs.1.end" })
			fresh := New(r.h, Options{})
			defer fresh.Close()
			srv := httptest.NewServer(fresh)
			defer srv.Close()
			for i, s := range []*httptest.Server{r.srv, srv} {
				if code, body := get(t, s, "/sessions/1/programs/1/output"); code != 404 || strings.Contains(body, "SECRET") {
					t.Errorf("web %d: %d %q", i+1, code, body)
				}
			}
			if code, body := get(t, srv, "/sessions/1/programs/2/output"); code != 404 {
				t.Errorf("program 2, whose own folder is now a link: %d %q", code, body)
			}
		})
	}
}

func TestBelow(t *testing.T) {
	for _, c := range []struct{ file, root, rest string }{
		{"/w/out/1.txt", "/w", "out/1.txt"},
		{"/w/.bittle/s1/out/1.txt", "/w", ".bittle/s1/out/1.txt"},
		{"/a/.bittle/w/.bittle/s1/out/2.txt", "/a/.bittle/w", ".bittle/s1/out/2.txt"},
		{"/w//.bittle/./s1/out/1.txt", "/w", ".bittle/s1/out/1.txt"},
		{"/out/1.txt", "/", "out/1.txt"},
		{"/1.txt", "/", "1.txt"},
		{"w/out/1.txt", "", ""},
		{"/w/../out/1.txt", "", ""},
	} {
		root, rest, err := below(c.file)
		if root != c.root || strings.Join(rest, "/") != c.rest || (err != nil) != (c.root == "") {
			t.Errorf("below(%q) = %q %q %v", c.file, root, rest, err)
		}
	}
}

// Options.Open runs off the event path: one that never answers holds no
// stream, and it is asked at most twice for a program, whatever it says.
func TestASlowOpenHoldsNoStream(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	r := openIn(t, t.TempDir(), "", Options{Open: func(*host.Session, string) (*os.File, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		<-release
		return nil, os.ErrPermission
	}}, "for i in 1 2 3 4 5 6; do echo $i; sleep 0.05; done; bittle done")
	defer close(release)
	ch, stop := r.stream("")
	defer stop()
	r.post("/sessions", `{"name":"o","text":"go"}`)
	next(t, ch, "the end, with Open held", func(e event) bool { return e.Data["kind"] == "programs.0.end" })
	next(t, ch, "idle", state("idle"))
	release <- struct{}{} // the first; the second, if any, then the rest
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	n := calls
	mu.Unlock()
	if n < 1 || n > 2 {
		t.Errorf("Open was called %d times for one program", n)
	}
}

// An offset past every page is an empty page, not a panic.
func TestHugeOffset(t *testing.T) {
	r := open(t, t.TempDir(), "echo hi; bittle done")
	ch, stop := r.stream("")
	defer stop()
	r.post("/sessions", `{"name":"a","text":"go"}`)
	next(t, ch, "the end", func(e event) bool { return e.Data["kind"] == "programs.0.end" })
	next(t, ch, "idle", state("idle"))
	for _, q := range []string{"offset=9223372036854775807", "offset=9223372036854775807&limit=4194304"} {
		if code, body, hd := r.do("GET", "/sessions/1/programs/1/output?"+q, "", false); code != 200 || body != "" || hd.Get("X-Bittle-Offset") != "3" {
			t.Errorf("output?%s: %d %q %v", q, code, body, hd)
		}
	}
	for _, q := range []string{"offset=9223372036854775807", "offset=9223372036854775807&limit=500", "offset=-9223372036854775808", "offset=1&limit=9223372036854775807"} {
		p := r.page(q)
		if p.Total != 1 || len(p.Rows) != map[bool]int{true: 1}[strings.HasPrefix(q, "offset=-")] {
			t.Errorf("%s: %+v", q, p)
		}
	}
}
