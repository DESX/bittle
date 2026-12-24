//go:build unix

package guard

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// readPrivate reads a token file only if it is this user's own regular file,
// readable by no one else, in a folder that only this user can change: a
// planted or swapped file would point the cli at someone else's server. The
// checks are made on the open file, so it can't be swapped in between.
func readPrivate(path string) ([]byte, error) {
	if err := mine(filepath.Dir(path)); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !fi.Mode().IsRegular() || !ok || int(st.Uid) != os.Getuid() || fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("guard: %s is not a private file of this user", path)
	}
	return io.ReadAll(io.LimitReader(f, 4096))
}

// mine checks that a folder belongs to this user and that no one else may
// write in it. A folder its group may write in passes if the group is the
// user's own, as with the one-user groups many systems give each user.
func mine(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	perm := fi.Mode().Perm()
	if !ok || int(st.Uid) != os.Getuid() || perm&0o002 != 0 || perm&0o020 != 0 && int(st.Gid) != os.Getgid() {
		return fmt.Errorf("guard: the folder %s is not this user's own", dir)
	}
	return nil
}
