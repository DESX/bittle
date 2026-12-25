package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/desx/bittle/host"
	"github.com/desx/bittle/settings"
	"github.com/desx/bittle/web"
	"github.com/desx/bittle/widgets"
)

// The page works under guard's CSP: no inline script, style or handler.
func TestPageHasNothingInline(t *testing.T) {
	b, err := page.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`<script(?:\s[^>]*)?>\s*[^<\s]|<style|\sstyle=|\son[a-z]+=`).Match(b) {
		t.Error("index.html has something inline")
	}
}

// The model answers every kind of request, and an operational program
// says its reply cap on its first line.
func TestModel(t *testing.T) {
	for _, kind := range []string{"operational", "watchdog", "compaction"} {
		r, err := model().Chat(context.Background(), host.Request{Kind: kind, MaxTokens: 300}, func(string) {})
		if err != nil || r.Text == "" || kind == "operational" && !strings.HasPrefix(r.Text, "# max_tokens=300\n") {
			t.Errorf("%s: %q %v", kind, r.Text, err)
		}
	}
}

// The widgets are served together, and none writes HTML or a style.
func TestWidgets(t *testing.T) {
	srv := httptest.NewServer(widgets.Handler(web.Widgets, settings.Widgets))
	defer srv.Close()
	for _, f := range []string{"client.js", "status.js", "settings.js", "new-session.js", "settings.css", "bittle.css"} {
		res, err := http.Get(srv.URL + "/" + f)
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("%s: %v %v", f, res, err)
		}
		res.Body.Close()
	}
	for _, f := range []string{"settings.js", "new-session.js"} {
		b, _ := settings.Widgets.ReadFile(f)
		if regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|\.style\b|setAttribute\(['"]style`).Match(b) {
			t.Errorf("%s writes HTML or a style", f)
		}
	}
}
