package main

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// The page works under guard's CSP: nothing inline, and its script writes
// no HTML and no style.
func TestPageHasNothingInline(t *testing.T) {
	b, err := pageFiles.ReadFile("page/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`<script(?:\s[^>]*)?>\s*[^<\s]|<style|\sstyle=|\son[a-z]+=`).Match(b) {
		t.Error("index.html has something inline")
	}
	js, _ := pageFiles.ReadFile("page/app.js")
	if regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|\.style\b|setAttribute\(['"]style`).Match(js) {
		t.Error("app.js writes HTML or a style")
	}
}

// The dispatch: usage mistakes are 2, a client command with no server 1.
func TestRun(t *testing.T) {
	data := filepath.Join(t.TempDir(), "x.trak")
	null, _ := os.Open(os.DevNull)
	defer null.Close()
	stderr, stdout := os.Stderr, os.Stdout
	os.Stderr, os.Stdout = null, null // the messages are cli's and flag's own
	defer func() { os.Stderr, os.Stdout = stderr, stdout }()
	for _, c := range []struct {
		args []string
		code int
	}{
		{nil, 2}, {[]string{"bogus"}, 2}, {[]string{"askpass"}, 2}, {[]string{"help"}, 0},
		{[]string{"serve", "-nope"}, 2}, {[]string{"serve", "extra"}, 2},
		{[]string{"-data", data, "list"}, 1}, {[]string{"-data", data, "send", "1"}, 2},
	} {
		if code := run(c.args); code != c.code {
			t.Errorf("%v: %d, want %d", c.args, code, c.code)
		}
	}
}
