package host

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

// A record damaged in the middle, with whole records after the damage, is
// refused with where the damage is, and left as it is.
func TestDamagedRecord(t *testing.T) {
	file := filepath.Join(t.TempDir(), "record.trak")
	h, err := Open(Options{File: file, Spec: func(*Session) (Spec, error) { return Spec{}, errors.New("none") }})
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	for i := 0; i < 3; i++ { // a few more whole records after the first ones
		h, err := Open(Options{File: file, Spec: func(*Session) (Spec, error) { return Spec{}, errors.New("none") }})
		if err != nil {
			t.Fatal(err)
		}
		h.Close()
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	mid := len(b) / 2
	damaged := append(append(append([]byte{}, b[:mid]...), []byte("\x00not a record\x00\n")...), b[mid:]...)
	if err := os.WriteFile(file, damaged, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Open(Options{File: file, Spec: func(*Session) (Spec, error) { return Spec{}, errors.New("none") }})
	if err == nil || !strings.Contains(err.Error(), "is damaged at byte") || !strings.Contains(err.Error(), "move it aside") {
		t.Fatalf("Open: %v", err)
	}
	if after, _ := os.ReadFile(file); string(after) != string(damaged) {
		t.Error("the damaged record was changed")
	}
}
