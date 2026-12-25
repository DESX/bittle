package replay_test

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/desx/bittle/kernel"
	"github.com/desx/bittle/replay"
)

var update = flag.Bool("update", false, "record testdata/corpus.trak again with the current host and kernel")

const corpus = "testdata/corpus.trak"

var opts = replay.Options{Settings: func(int) kernel.Settings { return replay.FromLimits(limits) }}

// every event kind the host records
var kinds = []string{"INBOX", "ABORT", "INFERENCE_DONE", "INFERENCE_TIMEOUT", "OPERATIONAL_DONE", "OPERATIONAL_TIMEOUT",
	"WATCHDOG_DONE", "WATCHDOG_TIMEOUT", "SET_WATCHDOG", "STOP", "KILL"}

// TestCorpus replays the kept sessions: recorded by an older kernel, they must
// be decided the same by this one. When a change means them to differ, see
// docs/REPLAY.md.
func TestCorpus(t *testing.T) {
	if *update {
		tmp := filepath.Join(t.TempDir(), "corpus.trak")
		record(t, tmp)
		r, err := replay.File(tmp, opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range kinds {
			if r.Kinds[k] == 0 {
				t.Fatalf("the new corpus has no %s event; record it again", k)
			}
		}
		b, err := os.ReadFile(tmp)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(corpus, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := replayed(t, corpus)
	for _, k := range kinds {
		if r.Kinds[k] == 0 {
			t.Errorf("the corpus has no %s event", k)
		}
	}
	t.Log(r.Summary())
}

// TestFresh records the sessions again, now, and replays them: the replay
// reads the record as this host writes it.
func TestFresh(t *testing.T) {
	file := filepath.Join(t.TempDir(), "fresh.trak")
	record(t, file)
	t.Log(replayed(t, file).Summary())
}

func replayed(t *testing.T, file string) *replay.Report {
	t.Helper()
	r, err := replay.File(file, opts)
	if err != nil {
		t.Fatal(err)
	}
	if r.Sessions != len(scenes()) || r.Steps == 0 {
		t.Fatalf("%d sessions, %d steps", r.Sessions, r.Steps)
	}
	for _, d := range r.Diffs {
		t.Errorf("the current kernel differs from the record:\n%s", d)
	}
	return r
}

// The settings matter: with other ones the same record differs, and says so.
func TestOtherSettings(t *testing.T) {
	r, err := replay.File(corpus, replay.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Diffs) == 0 {
		t.Fatal("the host's default settings replay the corpus as recorded")
	}
	if s := r.Diffs[0].String(); !strings.Contains(s, "recorded") || !strings.Contains(s, "now") {
		t.Fatalf("not readable:\n%s", s)
	}
}
