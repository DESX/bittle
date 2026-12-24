package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/desx/bittle/host"
)

func TestTermFlags(t *testing.T) {
	o, err := termOptions(nil, io.Discard)
	if err != nil || o.File != ".bittle/term.trak" || !o.Messaging || o.Dir != "" || o.Model == nil {
		t.Fatalf("defaults: %+v, %v", o, err)
	}
	o, err = termOptions([]string{"-messaging=false", "-dir", "work", "-file", "x.trak", "-max-tokens", "500", "-context", "-1"}, io.Discard)
	if err != nil || o.Messaging || o.Dir != "work" || o.File != "x.trak" || o.Limits.MaxTokens != 500 || o.Limits.Context != -1 {
		t.Fatalf("set: %+v, %v", o, err)
	}
	for _, bad := range [][]string{{"-key", "sk-1"}, {"-key-env", "A", "-key-file", "b"}, {"-url", "ftp://x"}, {"words"}} {
		if _, err := termOptions(bad, io.Discard); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
	if _, err := termOptions([]string{"-h"}, io.Discard); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: %v", err)
	}

	// The model is the endpoint's, with the name and the key the flags say.
	var auth, body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		auth, body = q.Header.Get("Authorization"), string(b)
		io.WriteString(w, `{"choices":[{"message":{"content":"echo hi"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	t.Setenv("TERM_TEST_KEY", "sk-test")
	o, err = termOptions([]string{"-url", server.URL + "/v1", "-model", "small", "-reasoning", "none", "-key-env", "TERM_TEST_KEY"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := o.Model.Chat(context.Background(), host.Request{Messages: []host.Message{{Role: "user", Text: "hi"}}}, func(string) {})
	if err != nil || reply.Text != "echo hi" || auth != "Bearer sk-test" || !strings.Contains(body, `"model":"small"`) || !strings.Contains(body, `"reasoning_effort":"none"`) {
		t.Errorf("reply %q, %v; auth %q; body %s", reply.Text, err, auth, body)
	}
}

// bittle term with nothing to read starts a session and leaves.
func TestTermMain(t *testing.T) {
	dir := t.TempDir()
	var out, errOut strings.Builder
	code := termMain([]string{"-file", filepath.Join(dir, "t.trak"), "-dir", dir}, strings.NewReader(""), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "-- session 1 main, idle") {
		t.Errorf("code %d\n%s\n%s", code, out.String(), errOut.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "t.trak")); err != nil {
		t.Error(err)
	}
	if code := termMain([]string{"-nothing"}, nil, &out, &errOut); code != 2 || strings.Count(errOut.String(), "-nothing") != 1 {
		t.Errorf("a bad flag: %d, %q", code, errOut.String())
	}
}
