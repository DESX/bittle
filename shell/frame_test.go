package shell

import (
	"bufio"
	"strings"
	"testing"
)

// The far end's frame lengths are refused out of range, never trusted: a
// negative or huge one is an error, not a panic or a huge allocation.
func TestFrameLengthRefused(t *testing.T) {
	for _, line := range []string{"O 1 0 -1", "O 1 0 -9223372036854775808", "O 1 0 1073741825"} {
		c := &conn{jobs: map[int]*job{}}
		err := func() (err error) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("%q: panic %v", line, p)
				}
			}()
			return c.frame(line, bufio.NewReader(strings.NewReader("data")))
		}()
		if err == nil {
			t.Errorf("%q was taken", line)
		}
	}
}
