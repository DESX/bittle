package replay_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// faults are deliberate mistakes in kernel/kernel.go. Each is built in with
// go's -overlay, so the kernel package itself is never changed, and
// bittle-replay must find each in the corpus and say where.
var faults = []struct {
	name, from, to string
	want           []string // in its report
}{
	{
		name: "the first look at a job comes at twice the time",
		from: "s.operational_timeout = now + s.config.watchdog_default_seconds\n",
		to:   "s.operational_timeout = now + 2*s.config.watchdog_default_seconds\n",
		want: []string{"INFERENCE_DONE at", "operational_timeout: recorded now + 0.4 s, now now + 0.8 s"},
	},
	{
		name: "done is not heard",
		from: "s.stop_requested = true",
		to:   "s.stop_requested = false",
		want: []string{"STOP at", "stop_requested: recorded true, now false"},
	},
	{
		name: "a message does not bring the look closer",
		from: "s.operational_timeout = s.operational_start_time + s.config.inbox_grace_seconds\n",
		to:   "\n",
		want: []string{"INBOX at", "operational_timeout: recorded now - "},
	},
}

func TestFaults(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the command four times")
	}
	src, err := os.ReadFile("../kernel/kernel.go")
	if err != nil {
		t.Fatal(err)
	}
	kernelGo, _ := filepath.Abs("../kernel/kernel.go")
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	run := func(t *testing.T, overlay string) (string, int) {
		args := []string{"run"}
		if overlay != "" {
			args = append(args, "-overlay", overlay)
		}
		args = append(append(append(args, "../cmd/bittle-replay"), limitFlags...), corpus)
		out, err := exec.Command(gobin, args...).CombinedOutput()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}
	t.Run("none", func(t *testing.T) {
		t.Parallel()
		if out, code := run(t, ""); code != 0 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
	})
	for _, f := range faults {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			if strings.Count(string(src), f.from) != 1 {
				t.Fatalf("kernel.go has %q %d times, not once: change the fault to fit", f.from, strings.Count(string(src), f.from))
			}
			dir := t.TempDir()
			faulty := filepath.Join(dir, "kernel.go")
			if err := os.WriteFile(faulty, []byte(strings.Replace(string(src), f.from, f.to, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(map[string]map[string]string{"Replace": {kernelGo: faulty}})
			overlay := filepath.Join(dir, "overlay.json")
			if err := os.WriteFile(overlay, b, 0o644); err != nil {
				t.Fatal(err)
			}
			out, code := run(t, overlay)
			if code != 1 {
				t.Fatalf("exit %d, not 1:\n%s", code, out)
			}
			for _, w := range f.want {
				if !strings.Contains(out, w) {
					t.Errorf("the report lacks %q:\n%s", w, out)
				}
			}
			t.Logf("the report:\n%s", out)
		})
	}
}
