//go:build unix

package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io/fs"
	"math/big"
	"net/http"
	"net/http/httptest"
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

// pieces finds the secret, or any 4 bytes of it, in text.
func pieces(secret, text string) []string {
	var found []string
	for i := 0; i+4 <= len(secret); i++ {
		if strings.Contains(text, secret[i:i+4]) {
			found = append(found, secret[i:i+4])
		}
	}
	return found
}

// A login goes through the page's API, a session runs through the
// connection, the endpoint refuses the key, the person logs out; then the
// whole record, every file the programs wrote, the logs, the events, every
// HTTP answer and the environments hold no piece of the key.
func TestLoginLeaksNothing(t *testing.T) {
	secret := key()
	var refuse atomic.Bool
	var sent atomic.Int32 // requests that carried the key
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret || refuse.Load() {
			w.WriteHeader(http.StatusUnauthorized) // as OpenAI does: the key's end, echoed
			fmt.Fprintf(w, `{"error":{"message":"Incorrect API key provided: sk-...%s"}}`, secret[len(secret)-4:])
			return
		}
		sent.Add(1)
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
		t.Fatalf("state %q, want %q: %s", v.State, want, v.Error)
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

	// A session runs a program through the connection: env, into the record.
	s, err := a.h.Start("leak")
	if err != nil {
		t.Fatal(err)
	}
	s.Send("user", "list the environment")
	for end := time.Now().Add(20 * time.Second); s.State() != "idle" || !strings.Contains(seen(), "programs.0.end"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the session is %s", s.State())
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
	if !strings.Contains(record, "PATH=") || !strings.Contains(record, "401") || !strings.Contains(record, upstream.URL) {
		t.Errorf("the record lacks the program's environment, the failure or the definition: the search proves nothing")
	}
	for what, text := range sources {
		if found := pieces(secret, text); len(found) > 0 {
			t.Errorf("%s holds pieces of the key: %q", what, found)
		}
	}
	t.Logf("searched %d sources, %d bytes of record, for the key and its %d pieces of 4", len(sources), len(record), len(secret)-3)
}
