//go:build unix

package guard

import (
	"os"
	"path/filepath"
	"testing"
)

// A token file that its group or anyone else may read or write is refused,
// whichever bit it is; one only its owner may use is read.
func TestReadPrivateRefusesGroupAndOthers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o600, 0o400, 0o700} {
		os.Chmod(path, mode)
		if b, err := readPrivate(path); err != nil || string(b) != "x" {
			t.Errorf("mode %o: %q %v, want it read", mode, b, err)
		}
	}
	for _, mode := range []os.FileMode{0o640, 0o620, 0o610, 0o604, 0o602, 0o601, 0o660} {
		os.Chmod(path, mode)
		if _, err := readPrivate(path); err == nil {
			t.Errorf("mode %o was accepted", mode)
		}
	}
}
