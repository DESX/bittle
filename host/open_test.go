package host

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A new record is this user's alone, and a Spec that fails at Start says so
// through ErrSpec, with nothing recorded.
func TestNewRecordAndSpecError(t *testing.T) {
	file := filepath.Join(t.TempDir(), "record.trak")
	bad := errors.New("no connection named main")
	h, err := Open(Options{File: file, Spec: func(*Session) (Spec, error) { return Spec{}, bad }})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if st, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("record: %v, %v", st.Mode(), err)
	}
	s, err := h.Start("x")
	if !errors.Is(err, ErrSpec) || !errors.Is(err, bad) || s != nil {
		t.Errorf("Start: %v, %v", s, err)
	}
	if n := len(h.Sessions()); n != 0 {
		t.Errorf("%d sessions recorded", n)
	}
}
