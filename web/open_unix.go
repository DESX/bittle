//go:build unix

package web

import (
	"errors"
	"os"
	"syscall"

	"github.com/desx/bittle/host"
)

// openOutput is Options.Open's default, for programs on this machine. The
// file is in the program's working folder, which the program can change, so
// it opens only a regular file of this user's with no other name (no hard
// link to another of the user's files), never through a link at its last
// step, and never waits: a FIFO there would hold every request.
func openOutput(_ *host.Session, file string) (*os.File, error) {
	fd, err := syscall.Open(file, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: file, Err: err}
	}
	var st syscall.Stat_t
	err = syscall.Fstat(fd, &st)
	switch {
	case err != nil:
	case st.Mode&syscall.S_IFMT != syscall.S_IFREG:
		err = errors.New("not a regular file")
	case int(st.Uid) != os.Getuid():
		err = errors.New("not a file of this user's") // a link in a folder above it
	case st.Nlink != 1:
		err = errors.New("the file has another name") // a hard link to one of this user's files
	default:
		err = syscall.SetNonblock(fd, false)
	}
	if err != nil {
		syscall.Close(fd)
		return nil, &os.PathError{Op: "open", Path: file, Err: err}
	}
	return os.NewFile(uintptr(fd), file), nil
}
