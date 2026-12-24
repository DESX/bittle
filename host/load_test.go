package host

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	trak "github.com/desx/trak/go"
)

// idleModel is never asked: every session in the big file is idle.
type idleModel struct{}

func (idleModel) Chat(context.Context, Request, func(string)) (Reply, error) {
	return Reply{}, fmt.Errorf("not asked")
}

type noRunner struct{}

func (noRunner) Run(int, string, []string) (Job, error) { return nil, fmt.Errorf("no runs") }
func (noRunner) Close() error                           { return nil }

// Open reads only what resume needs: on a file of many turns it reads a few
// hundred items of each session, whatever the number of turns. The times are
// only logged, since a busy machine makes them say little.
func TestLoadReadsLittle(t *testing.T) {
	const sessions, turns = 10, 2000
	file := filepath.Join(t.TempDir(), "big.trak")
	w, err := trak.OpenWriter(file, schema(nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	err = w.Bulk(func() error {
		for n := 0; n < sessions; n++ {
			if _, err := w.Append("sessions", map[string]any{}); err != nil {
				return err
			}
		}
		for i := 0; i < turns; i++ {
			for n := 0; n < sessions; n++ {
				at := fmt.Sprintf("sessions.%d.", n)
				use := "run"
				if i == turns-10 {
					use = "notes"
				}
				for _, a := range []struct {
					list string
					v    any
				}{
					{"inbox", map[string]any{"source": "user", "text": fmt.Sprintf("message %d", i)}},
					{"events", map[string]any{"kind": "INBOX", "now": 1000 + i}},
					{"prompts", map[string]any{"kind": "operational", "messages": true, "text": fmt.Sprintf("user: message %d", i)}},
					{"events", map[string]any{"kind": "INFERENCE_DONE", "now": 1000 + i}},
					{"replies", map[string]any{"prompt": i, "use": use, "tokens": 100, "text": "echo hi; bittle done"}},
					{"programs", map[string]any{"kind": "job", "text": "echo hi; bittle done"}},
					{fmt.Sprintf("programs.%d.output", i), "/tmp/out"},
					{fmt.Sprintf("programs.%d.end", i), map[string]any{"how": "exit code 0", "code": 0, "seconds": 0, "bytes": 3, "head": "hi\n", "tail": "hi\n"}},
					{"events", map[string]any{"kind": "OPERATIONAL_DONE", "now": 1000 + i}},
					{"kernel", kstate{Inference: "none"}},
				} {
					if _, err := w.Append(at+a.list, a.v); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	t.Logf("wrote %d turns in %v", sessions*turns, time.Since(began))

	began = time.Now()
	f, err := trak.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	v := f.Latest()
	for n := 0; n < sessions; n++ {
		for _, list := range []string{"events", "kernel", "inbox", "notes", "prompts", "replies", "programs"} {
			l, _ := v.List(fmt.Sprintf("sessions.%d.%s", n, list))
			if _, err := trak.Items[item](l, 0, l.Len()); err != nil && list != "notes" && list != "kernel" {
				t.Fatal(list, err)
			}
		}
	}
	f.Close()
	all := time.Since(began)

	began = time.Now()
	itemsRead.Store(0)
	h, err := Open(Options{File: file, Spec: func(*Session) (Spec, error) {
		return Spec{Model: idleModel{}, Runner: func(RunnerConfig) (Runner, error) { return noRunner{}, nil }}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	load := time.Since(began)
	s := h.Sessions()[sessions-1]
	var history int
	h.call(func() { history = len(s.history) })
	h.Close()
	read := itemsRead.Load()
	t.Logf("Open: %v, %d items; reading every item: %v, %d", load, read, all, sessions*turns*10)
	if history != 18 { // the 9 turns after the notes
		t.Errorf("history: %d messages", history)
	}
	if read > sessions*300 {
		t.Errorf("Open read %d items", read)
	}
}
