package shell

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/desx/bittle/host"
)

// Without a Folder the runner works in .bittle/sN, never in the working
// directory itself, whose own ctl/, bin/bittle and .gitignore stay as they
// were.
func TestNoFolder(t *testing.T) {
	dir := t.TempDir()
	mine := map[string]string{"ctl/notes.txt": "keep me", "bin/bittle": "my own tool", ".gitignore": "*.o\n"}
	for name, text := range mine {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Runner(Options{Workdir: dir})(host.RunnerConfig{Session: 7})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if res := wait(t, r, 1, "pwd"); res.Code != 0 || strings.TrimSpace(res.Head) != dir {
		t.Fatalf("pwd: %+v", res)
	}
	for name, text := range mine {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != text {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".bittle", "s7", "ctl")); err != nil {
		t.Errorf("the session's folder: %v", err)
	}
}

// Two sessions in one folder would kill each other's jobs: the second is
// refused while the first lives, a new runner of the same session takes the
// folder over, and a folder that is not a plain path below the working
// directory is refused.
func TestFolders(t *testing.T) {
	dir := t.TempDir()
	o := Options{Workdir: dir, Folder: ".bittle/shared"}
	one, err := Runner(o)(host.RunnerConfig{Session: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Runner(o)(host.RunnerConfig{Session: 2}); err == nil || !strings.Contains(err.Error(), "session 1's") {
		t.Errorf("a second session in the folder: %v", err)
	}
	again, err := Runner(o)(host.RunnerConfig{Session: 1})
	if err != nil {
		t.Errorf("the same session again: %v", err)
	}
	one.Close()
	again.Close()
	two, err := Runner(o)(host.RunnerConfig{Session: 2})
	if err != nil {
		t.Errorf("after both closed: %v", err)
	} else {
		two.Close()
	}
	for _, bad := range []string{"/tmp/x", ".", "./", "a/../b", "..", "a//b", "a/./b", `a\b`} {
		if _, err := Runner(Options{Workdir: dir, Folder: bad})(host.RunnerConfig{Session: 3}); err == nil {
			t.Errorf("folder %q: allowed", bad)
		}
	}
}

// A runner of another process, here the same folder through a link, is
// refused by the lock runner.sh takes in the folder, and the first one's job
// goes on.
func TestFolderLock(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("no flock")
	}
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	one := open(t, Options{Workdir: dir, Folder: ".bittle/x"}, host.RunnerConfig{Session: 1})
	j, err := one.Run(1, "sleep 20; echo done", nil)
	if err != nil {
		t.Fatal(err)
	}
	two := open(t, Options{Workdir: link, Folder: ".bittle/x"}, host.RunnerConfig{Session: 2})
	if _, err := two.Run(1, "echo hi", nil); err == nil || !strings.Contains(err.Error(), "in use by another runner") {
		t.Errorf("a second runner in the folder: %v", err)
	}
	select {
	case <-j.Done():
		t.Errorf("the first one's job ended: %+v", j.Result())
	default:
	}
}

// A program that leaves a link where a later program's output goes, hard or
// symbolic, can't make the runner empty or write the file it points to.
func TestOutputLink(t *testing.T) {
	dir := t.TempDir()
	precious := filepath.Join(t.TempDir(), "precious.txt")
	if err := os.WriteFile(precious, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := open(t, Options{Workdir: dir}, host.RunnerConfig{Session: 1})
	plant := fmt.Sprintf("ln %q out/10.txt && ln -s %q out/11.txt", precious, precious)
	if res := wait(t, r, 1, "cd .bittle/s1 && "+plant); res.Code != 0 {
		t.Fatalf("planting: %+v", res)
	}
	for _, n := range []int{10, 11} {
		if res := wait(t, r, n, "echo after"); res.Code != 0 || res.Head != "after\n" {
			t.Errorf("job %d: %+v", n, res)
		}
	}
	if b, _ := os.ReadFile(precious); string(b) != "keep me\n" {
		t.Errorf("the linked file: %q", b)
	}
}
