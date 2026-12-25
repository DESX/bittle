//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The README shows this program whole; it must be the one that is tested.
func TestREADME(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "```go\n"+string(program)+"```\n") {
		t.Error("README.md does not show examples/ask/main.go as it is")
	}
}

func TestExample(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "ask")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	folder := filepath.Join(dir, "files")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(folder, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ { // the second time on the same record
		out, err := exec.Command(bin, "-folder", folder, "How many files are here?").CombinedOutput()
		if want := "start: Looking\ndone: There are 2 files.\n"; err != nil || string(out) != want {
			t.Errorf("run %d: %v, got\n%s\nwant\n%s", i+1, err, out, want)
		}
	}
}
