//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A kill -9 in the middle of the count loses no number and repeats none.
func TestKilled(t *testing.T) {
	dir := t.TempDir()
	bin, data := filepath.Join(dir, "restart"), filepath.Join(dir, "data")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	count := func() string {
		b, _ := os.ReadFile(filepath.Join(data, "count.txt"))
		return string(b)
	}
	first := exec.Command(bin, "-dir", data, "-to", "5")
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); !strings.HasPrefix(count(), "1\n2\n"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			first.Process.Kill()
			t.Fatalf("the count did not begin: %q", count())
		}
	}
	first.Process.Kill() // SIGKILL
	first.Wait()
	if c := count(); strings.Contains(c, "5") {
		t.Fatalf("it was killed too late: %q", c)
	}
	out, err := exec.Command(bin, "-dir", data, "-to", "5").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"The host was stopped and has started again.", "done: Counted to 5"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the second run does not say %q:\n%s", want, out)
		}
	}
	if got := count(); got != "1\n2\n3\n4\n5\n" {
		t.Errorf("the count is %q", got)
	}
}
