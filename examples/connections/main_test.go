//go:build unix

package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/desx/bittle/connections"
	"github.com/desx/bittle/host"
)

// The page works under guard's CSP: no inline script, style or handler.
func TestPageHasNothingInline(t *testing.T) {
	b, _ := page.ReadFile("index.html")
	if regexp.MustCompile(`<script(?:\s[^>]*)?>\s*[^<\s]|<style|\sstyle=|\son[a-z]+=`).Match(b) {
		t.Error("index.html has something inline")
	}
}

// key makes a secret whose every 4 bytes hold a character that the record,
// the logs and an environment don't, so finding any of them is a leak and
// never chance.
func key() string {
	const rare, plain = "^~|`", "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnpqrstuvwxyz23456789"
	var b strings.Builder
	for i := 0; i < 24; i++ {
		set := plain
		if i%2 == 1 {
			set = rare
		}
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
		b.WriteByte(set[n.Int64()])
	}
	return b.String()
}

// pieces finds the secret, or any 4 bytes of it, in text; and any 8 bytes
// of it encoded: URL-encoded, escaped in JSON to the last character, or in
// base64. (4 bytes of an encoded form could be chance in a big record.)
func pieces(secret, text string) []string {
	var found []string
	look := func(s string, n int) {
		for i := 0; i+n <= len(s); i++ {
			if strings.Contains(text, s[i:i+n]) {
				found = append(found, s[i:i+n])
			}
		}
	}
	look(secret, 4)
	for _, f := range encoded(secret) {
		look(f, 8)
	}
	return found
}

func encoded(s string) []string {
	return []string{url.QueryEscape(s), url.PathEscape(s), escapeAll(s),
		base64.StdEncoding.EncodeToString([]byte(s)), base64.URLEncoding.EncodeToString([]byte(s))}
}

// escapeAll writes s as JSON escapes only, \u0041 for A.
func escapeAll(s string) string {
	var b strings.Builder
	for _, r := range s {
		fmt.Fprintf(&b, "\\u%04x", r)
	}
	return b.String()
}

// A login goes through the page's API, a session runs through the
// connection, the endpoint refuses the key, the person logs out; then the
// whole record, every file the programs wrote, the logs, the events, every
// HTTP answer and the environments hold no piece of the key.
func TestLoginLeaksNothing(t *testing.T) {
	secret := key()
	var refuse, echoing atomic.Bool
	var sent atomic.Int32 // requests that carried the key
	// What a hostile endpoint echoes, in turn, while echoing: the key in
	// error messages, encoded, and inside replies. unscrubbed is what each
	// would have put in the record without the module's scrubbing.
	type echo struct {
		status     int
		body       string
		unscrubbed string
	}
	sse := func(parts ...string) string {
		var b strings.Builder
		for _, p := range parts {
			j, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": p}}}})
			fmt.Fprintf(&b, "data: %s\n\n", j)
		}
		return b.String() + "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	}
	reply := "echo 'Authorization: Bearer " + secret + "'\nbittle done"
	var split []string
	for i := 0; i < len(reply); i += 3 {
		split = append(split, reply[i:min(i+3, len(reply))])
	}
	echoes := []echo{
		{500, `{"error":{"message":"bad key ` + url.QueryEscape(secret) + `"}}`, "bad key " + url.QueryEscape(secret)},
		{500, `{"error":{"message":"bad key ` + base64.StdEncoding.EncodeToString([]byte(secret)) + `"}}`, base64.StdEncoding.EncodeToString([]byte(secret))},
		{500, `{"error":{"message":"bad key ` + escapeAll(secret) + `"}}`, "bad key " + secret},
		{200, `{"choices":[{"finish_reason":"stop","message":{"content":` + string(must(json.Marshal(reply))) + `}}]}`, reply},
		{-200, sse(split...), reply},
	}
	var echoed atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret || refuse.Load() {
			w.WriteHeader(http.StatusUnauthorized) // as OpenAI does: the key's end, echoed
			fmt.Fprintf(w, `{"error":{"message":"Incorrect API key provided: sk-...%s"}}`, secret[len(secret)-4:])
			return
		}
		sent.Add(1)
		if i := int(echoed.Load()); echoing.Load() && i < len(echoes) {
			echoed.Add(1)
			e := echoes[i]
			switch {
			case e.status < 0:
				w.Header().Set("Content-Type", "text/event-stream")
			case e.status == 200:
				w.Header().Set("Content-Type", "application/json")
			default:
				w.WriteHeader(e.status)
			}
			w.Write([]byte(e.body))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop",
			"message": map[string]string{"content": "env | sort; ps -ef >/dev/null 2>&1\nbittle done listed"}}}})
	}))
	defer upstream.Close()

	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	var logMu sync.Mutex
	var logs strings.Builder
	logf := func(f string, a ...any) { logMu.Lock(); fmt.Fprintf(&logs, f+"\n", a...); logMu.Unlock() }
	a, err := build(dir, "main", host.Limits{Retry: 50 * time.Millisecond}, logf)
	if err != nil {
		t.Fatal(err)
	}
	defer a.h.Close()
	var events strings.Builder
	var evMu sync.Mutex
	defer a.h.Subscribe(func(e host.Event) {
		b, _ := json.Marshal(e)
		evMu.Lock()
		events.Write(b)
		evMu.Unlock()
	})()

	seen := func() string { evMu.Lock(); defer evMu.Unlock(); return events.String() }
	var answers strings.Builder
	call := func(path string, body any) connections.Connection {
		t.Helper()
		b, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", "/api/connections"+path, strings.NewReader(string(b)))
		r.Header.Set("X-Bittle", "1")
		w := httptest.NewRecorder()
		a.handler.ServeHTTP(w, r)
		fmt.Fprintf(&answers, "%d %v %s\n", w.Code, w.Header(), w.Body.String())
		var v connections.Connection
		json.Unmarshal(w.Body.Bytes(), &v)
		return v
	}
	state := func(want string) connections.Connection {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if v, _ := a.c.Get("main"); v.State == want {
				return v
			}
		}
		v, _ := a.c.Get("main")
		t.Errorf("state %q, want %q: %s", v.State, want, v.Error) // not fatal: the search below still runs
		return v
	}

	if v := call("", map[string]string{"name": "main", "url": upstream.URL + "/v1", "model": "m", "method": "bearer"}); v.State != connections.NeedsLogin {
		t.Fatalf("a new connection: %+v", v)
	}
	if v := call("/main/login", map[string]string{"key": secret}); v.State != connections.Ready {
		t.Fatalf("login: %+v", v)
	}
	if v := call("/main/check", nil); v.State != connections.Ready {
		t.Fatalf("check: %+v", v)
	}

	// A session runs a program through the connection: env, into the record,
	// after each echo in turn, each of which fails its request.
	echoing.Store(true)
	s, err := a.h.Start("leak")
	if err != nil {
		t.Fatal(err)
	}
	s.Send("user", "list the environment")
	// The host stops after 5 failed requests in a row: the echoes. Then ask
	// again. (Without scrubbing the 4th, a reply, runs, and the session is
	// idle after it.)
	for end := time.Now().Add(20 * time.Second); echoed.Load() < int32(len(echoes)-1) || s.State() != "idle"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the session is %s, after %d echoes", s.State(), echoed.Load())
		}
	}
	s.Send("user", "list the environment")
	for end := time.Now().Add(20 * time.Second); s.State() != "idle" || !strings.Contains(seen(), "programs.0.end"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the session is %s, after %d echoes", s.State(), echoed.Load())
		}
	}

	// The endpoint refuses the key: the connection needs a login, and the
	// session's failed request is recorded with a scrubbed reason.
	refuse.Store(true)
	s.Send("user", "again")
	v := state(connections.NeedsLogin)
	if !strings.Contains(v.Error, "401") {
		t.Errorf("the person is not told why: %q", v.Error)
	}
	s.Stop()
	refuse.Store(false)
	call("/main/login", map[string]string{"key": secret})
	state(connections.Ready)
	if v := call("/main/logout", nil); v.State != connections.NeedsLogin {
		t.Errorf("logout: %+v", v)
	}
	if sent.Load() < 2 {
		t.Fatalf("the key went with %d requests: the test proves nothing", sent.Load())
	}
	a.h.Close()

	// Everything there is to see.
	sources := map[string]string{"the logs": logs.String(), "the events": seen(),
		"the HTTP answers": answers.String(), "this process's environment": strings.Join(os.Environ(), "\n")}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			sources[p] = string(b)
		}
		return nil
	})
	record := sources[filepath.Join(dir, "sessions.trak")]
	if !strings.Contains(record, "PATH=") || !strings.Contains(record, "401") || !strings.Contains(record, upstream.URL) ||
		!strings.Contains(record, "500 Internal Server Error: bad key") || !strings.Contains(record, "echoing") {
		t.Errorf("the record lacks the program's environment, a failure, an echo or the definition: the search proves nothing")
	}
	if n := echoed.Load(); n != int32(len(echoes)) {
		t.Errorf("%d of %d echoes were sent", n, len(echoes))
	}
	// Each echo, unscrubbed, is found: so the search would see it.
	for i, e := range echoes {
		if len(pieces(secret, e.unscrubbed)) == 0 {
			t.Errorf("echo %d, unscrubbed, is not found by the search: %q", i, e.unscrubbed)
		}
	}
	for what, text := range sources {
		if found := pieces(secret, text); len(found) > 0 {
			t.Errorf("%s holds pieces of the key: %q", what, found)
		}
	}
	t.Logf("searched %d sources, %d bytes of record, for the key and its %d pieces of 4", len(sources), len(record), len(secret)-3)
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}
