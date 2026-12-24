//go:build unix

package guard

import (
	"fmt"
	"os"
	"syscall"
)

// private refuses a token file that another user owns or that others may
// read: a planted file would point the cli at someone else's server.
func private(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok || int(st.Uid) != os.Getuid() || fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("guard: %s is not a private file of this user", path)
	}
	return nil
}
