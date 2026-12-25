package shell

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestLocalBash(t *testing.T) {
	if got := LocalBash(Programs{Bash: "/opt/bash", SSH: "ssh2"}); got != "/opt/bash" {
		t.Errorf("Programs.Bash: got %q", got)
	}
	if runtime.GOOS != "windows" {
		if got := LocalBash(Programs{}); got != "bash" {
			t.Errorf("no Programs.Bash: got %q, want bash", got)
		}
		return
	}
	// On Windows, Git for Windows' bash.exe under ProgramFiles comes before
	// the bash.exe on PATH.
	dir := t.TempDir()
	b := filepath.Join(dir, "Git", "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(b), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ProgramFiles", dir)
	t.Setenv("ProgramW6432", "")
	if got := LocalBash(Programs{}); got != b {
		t.Errorf("got %q, want %q", got, b)
	}
	if got := command(nil, Programs{}, nil)[0]; got != b {
		t.Errorf("command runs %q, want %q", got, b)
	}
}
