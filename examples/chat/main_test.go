package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/desx/bittle/history"
	"github.com/desx/bittle/host"
)

// The page works under guard's CSP: no inline script, style or handler.
func TestPageHasNothingInline(t *testing.T) {
	b, err := page.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	if regexp.MustCompile(`<script(?:\s[^>]*)?>\s*[^<\s]|<style|\sstyle=|\son[a-z]+=`).MatchString(html) {
		t.Error("index.html has something inline")
	}
	if !strings.Contains(html, `<meta name="bittle-base" content="/api/">`) {
		t.Error("index.html does not tell client.js where web is")
	}
}

// The model answers every kind of request, so a session never hangs.
func TestModel(t *testing.T) {
	for _, kind := range []string{"operational", "watchdog", "compaction"} {
		r, err := model().Chat(context.Background(), host.Request{Kind: kind}, func(string) {})
		if err != nil || r.Text == "" {
			t.Errorf("%s: %q %v", kind, r.Text, err)
		}
	}
}

// A generated session opens idle, and history reads it whole: every turn,
// with messaging's messages.
func TestGenerate(t *testing.T) {
	dir := t.TempDir()
	h, err := open(dir, 300)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if s := h.Session(1); s == nil || s.State() != "idle" {
		t.Fatalf("session 1: %v", s)
	}
	w := httptest.NewRecorder()
	history.Handler(h.File().File).ServeHTTP(w, httptest.NewRequest("GET", "/?session=1&lists=inbox,agent,programs,replies&offset=-5&limit=5", nil))
	var p history.Page
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	last := p.Rows[len(p.Rows)-1].Cells
	if p.Turns < 300 || last.Kind != "agent" || last.Text != "All 300 steps are done." {
		t.Errorf("turns %d, last row %+v", p.Turns, last)
	}
}
