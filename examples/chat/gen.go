package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	trak "github.com/desx/trak/go"
)

// generate writes a session of n turns straight through trak, the way the
// host records one (host/record.go) and messaging adds its messages, as
// history's own test generator does: a prompt, its reply, the job it ran with
// its file and end, and the job's start message; every fifth turn a message
// of the user first, every seventh a watchdog look, every 2,500th a
// compaction. The file must already hold the host's schema and no session
// that is running. It ends idle, so the host resumes it without asking the
// model. Every program's file is one real file, so its full output can be
// read.
func generate(path, dir string, n int) error {
	out := filepath.Join(dir, "generated.out")
	if err := os.WriteFile(out, []byte(strings.Repeat("some output of the job\n", 400)), 0o600); err != nil {
		return err
	}
	clock := time.Now().Add(-time.Duration(n) * 2 * time.Second)
	w, err := trak.OpenWriter(path, "", &trak.Options{Now: func() time.Time { return clock }})
	if err != nil {
		return err
	}
	var at string
	prompts, programs := 0, 0
	add := func(list string, v any) {
		clock = clock.Add(150 * time.Millisecond)
		if err == nil {
			_, err = w.Append(at+"."+list, v)
		}
	}
	event := func(kind string) { add("events", map[string]any{"kind": kind, "now": clock.UnixMilli()}) }
	prompt := func(kind, text string) {
		event("INFERENCE_DONE")
		add("prompts", map[string]any{"kind": kind, "messages": false, "text": text})
		prompts++
	}
	reply := func(use, text string) {
		add("replies", map[string]any{"prompt": prompts - 1, "use": use, "tokens": 1000 + prompts, "text": text})
	}
	program := func(kind, text, output string) {
		add("programs", map[string]any{"kind": kind, "text": text})
		add(fmt.Sprintf("programs.%d.output", programs), out)
		programs++
		add(fmt.Sprintf("programs.%d.end", programs-1), map[string]any{"how": "exit code 0", "code": 0, "seconds": 1,
			"bytes": 400 * 23, "head": output, "tail": output})
		event("OPERATIONAL_DONE")
	}
	message := func(kind, text string, watchdog bool) {
		add("messages", map[string]any{"who": "agent", "kind": kind, "text": text, "program": programs, "prompt": prompts, "watchdog": watchdog})
	}
	turn := func(t int) {
		if t%5 == 1 {
			add("inbox", map[string]any{"source": "user", "text": fmt.Sprintf("Message %d of the user:\nplease do step %d", t, t)})
			event("INBOX")
		}
		if t%2500 == 0 {
			prompt("compaction", "The context is full.")
			reply("notes", fmt.Sprintf("Notes at turn %d:\nthe user wants all the steps done, one by one.", t))
		}
		script := fmt.Sprintf("bittle start 1 \"Doing step %d\"\nfor i in 1 2 3; do echo step %d $i; done", t, t)
		prompt("operational", fmt.Sprintf("Program %d ended after 1 s, exit code 0.", programs))
		reply("run", script)
		program("job", script, fmt.Sprintf("step %d 1\nstep %d 2\nstep %d 3\n", t, t, t))
		message("start", fmt.Sprintf("Doing step %d", t), false)
		if t%3 == 0 {
			message("chat", fmt.Sprintf("Step %d is a longer one. %s", t, strings.Repeat("It has more to say. ", t%17)), false)
		}
		if t%7 == 0 {
			prompt("watchdog", "Watchdog turn: the program goes on.")
			reply("run", "tail -3 \"$BITTLE_OUTPUT\"; bittle ok")
			program("watchdog", "tail -3 \"$BITTLE_OUTPUT\"; bittle ok", "ok\n")
		}
	}
	err = w.Bulk(func() error {
		var a trak.Append
		if a, err = w.Append("sessions", map[string]any{}); err != nil {
			return err
		}
		at = a.Path
		add("name", fmt.Sprintf("%d turns", n))
		return err
	})
	for done := 0; done < n && err == nil; done += 500 {
		err = w.Bulk(func() error { // a Bulk holds its writes in memory: 500 turns at a time
			for t := done + 1; t <= min(done+500, n); t++ {
				turn(t)
			}
			return err
		})
	}
	if err == nil {
		err = w.Bulk(func() error { message("done", fmt.Sprintf("All %d steps are done.", n), false); return err })
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return err
}
