package bittle

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestOnlyEnds(t *testing.T) {
	for script, want := range map[string]bool{
		`sophie done "Created notes.txt with 5 lines."`: true,
		"sophie done \"two\nlines\"":                    true,
		`  sophie blocked 'which port?'`:                true,
		`sophie done all is well`:                       true,
		"# finished\nsophie done \"ok\"":                true,
		`sophie done "ok"; rm -rf x`:                    false,
		`sophie done "$(rm -rf x)"`:                     false,
		"sophie done ok\nrm x":                          false,
		`sophie done "a" "b"`:                           false,
		`sophie done ok > file`:                         false,
		`echo hi; sophie done "ok"`:                     false,
		`sophie start 1 "x"`:                            false,
		`sophie done`:                                   false,
	} {
		if _, got := onlyEnds(script, "sophie"); got != want {
			t.Errorf("%q: %v", script, got)
		}
	}
	if level, summary, ok := parseStart(`sophie done "5 lines"`, "sophie"); !ok || level != 1 || summary != "done" {
		t.Error(level, summary, ok)
	}
}

// A backend whose requests fail is shown as failing, not ready, until one works.
func TestBackendFailing(t *testing.T) {
	e, err := Open(Config{File: t.TempDir() + "/t.trak", TimeScale: 20})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx := context.Background()
	for _, args := range [][]string{
		{"backend", "add", "dead", "http", "url=http://127.0.0.1:9/v1", "model=x", "login=none"},
		{"session", "start", "--set", "backend=dead", "hello"},
	} {
		if out, code := e.Command(ctx, args); code != 0 {
			t.Fatalf("%v: %s", args, out)
		}
	}
	for limit := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		for _, b := range e.Backends() {
			if b.Name == "dead" && b.State == "failing" {
				if !strings.Contains(b.Note, "refused") {
					t.Errorf("note: %s", b.Note)
				}
				return
			}
		}
		if time.Now().After(limit) {
			t.Fatalf("still %+v", e.Backends())
		}
	}
}

// A check script needs no start call; a main script still does.
func TestCheckNeedsNoStart(t *testing.T) {
	script := "sophie chat \"42\""
	for kind, want := range map[string]bool{"watchdog": true, "timeout": true, "user": false, "auto": false} {
		if _, _, ok := startOf(script, "sophie", kind); ok != want {
			t.Errorf("%s: %v", kind, ok)
		}
	}
	if level, summary, ok := startOf("sophie start 3 \"look\"\nls", "sophie", "watchdog"); !ok || level != 3 || summary != "look" {
		t.Error(level, summary, ok)
	}
}
