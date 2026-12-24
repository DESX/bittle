//go:build !unix

package guard

import (
	"io"
	"os"
)

// readPrivate checks nothing here: on Windows a file's mode means nothing, and
// what keeps it private is the folder's access list (see docs/SECURITY.md).
func readPrivate(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 4096))
}
