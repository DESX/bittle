//go:build !unix

package web

import (
	"errors"
	"os"

	"github.com/desx/bittle/host"
)

// openOutput is Options.Open's default, for programs on this machine. The
// file is in the program's working folder, which the program can change, so
// it opens only a regular file: not a link or another reparse point, and the
// same file it looked at before it opened it.
func openOutput(_ *host.Session, file string) (*os.File, error) {
	before, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, &os.PathError{Op: "open", Path: file, Err: errors.New("not a regular file")}
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	if now, err := f.Stat(); err != nil || !now.Mode().IsRegular() || !os.SameFile(before, now) {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: file, Err: errors.New("the file changed as it was opened")}
	}
	return f, nil
}
