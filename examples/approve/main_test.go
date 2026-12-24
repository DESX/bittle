package main

import (
	"context"
	"regexp"
	"strings"
	"testing"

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

// The model answers every kind of request, so a session never hangs, and
// ends the task when it is told no.
func TestModel(t *testing.T) {
	for _, kind := range []string{"operational", "watchdog", "compaction"} {
		r, err := model().Chat(context.Background(), host.Request{Kind: kind}, func(string) {})
		if err != nil || r.Text == "" {
			t.Errorf("%s: %q %v", kind, r.Text, err)
		}
	}
	no := host.Request{Kind: "operational", Messages: []host.Message{{Role: "user", Text: "Your last program was not run: the user said no. later"}}}
	if r, _ := model().Chat(context.Background(), no, func(string) {}); r.Text != `bittle done "Not run. You said: later"` {
		t.Errorf("told no: %q", r.Text)
	}
}
