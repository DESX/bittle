//go:build unix && !linux

package web

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// walk opens file, refusing a link at any step below the folder below
// gives. Go's syscall has no openat here, so it looks at each folder on
// the way before and after the open, and refuses one that is a link or
// changed: that narrows a swap in the moment of the open, but does not
// close it, as openat does on Linux.
func walk(file string) (int, error) {
	root, rest, err := below(file)
	if err != nil {
		return -1, err
	}
	look := func() ([]os.FileInfo, error) {
		var dirs []os.FileInfo
		p := root
		for _, name := range rest[:len(rest)-1] {
			p = filepath.Join(p, name)
			st, err := os.Lstat(p)
			if err != nil {
				return nil, err
			}
			if !st.IsDir() {
				return nil, linked(syscall.ENOTDIR)
			}
			dirs = append(dirs, st)
		}
		return dirs, nil
	}
	before, err := look()
	if err != nil {
		return -1, err
	}
	fd, err := syscall.Open(filepath.Join(append([]string{root}, rest...)...),
		syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return -1, linked(err)
	}
	after, err := look()
	for i := range before {
		if err == nil && !os.SameFile(before[i], after[i]) {
			err = errors.New("a folder on the way to it changed as it was opened")
		}
	}
	if err != nil {
		syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}
