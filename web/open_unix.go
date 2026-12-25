//go:build unix

package web

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/desx/bittle/host"
)

// openOutput is Options.Open's default, for programs on this machine. The
// file is below the program's working folder, which the program can change,
// so it goes there one step at a time from that folder and through no link
// (see walk), and opens only a regular file of this user's with no other
// name (no hard link to another of the user's files), and never waits: a
// FIFO there would hold every request.
func openOutput(_ *host.Session, file string) (*os.File, error) {
	fd, err := walk(file)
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
		err = errors.New("not a file of this user's")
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

// below splits the absolute path of an output file at the folder the
// program can't change: the one that holds the path's last ".bittle" (the
// working folder, where shell's runner keeps a session's folder), or else
// the file's grandparent (the runner's folder, which holds out/). What
// comes after it is the program's, and is gone through without a link.
func below(file string) (root string, rest []string, err error) {
	if !filepath.IsAbs(file) || strings.Contains("/"+file+"/", "/../") {
		return "", nil, errors.New("not an absolute path without ..")
	}
	parts := strings.Split(filepath.Clean(file)[1:], "/")
	at := max(len(parts)-2, 0)
	for i := len(parts) - 2; i >= 0; i-- {
		if parts[i] == ".bittle" {
			at = i
			break
		}
	}
	return "/" + strings.Join(parts[:at], "/"), parts[at:], nil
}

// linked says what a refused step was, if it was a link.
func linked(err error) error {
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return errors.New("a link, or not a folder, on the way to it")
	}
	return err
}
