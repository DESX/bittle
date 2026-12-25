package history

import (
	"strings"
	"testing"
)

// A head and tail that together are exactly the output, or overlap by one
// byte, show the whole output once; one byte more is said to be left out.
func TestOutputEdges(t *testing.T) {
	const head, tail = "abcd", "efgh"
	for _, c := range []struct {
		bytes int64
		head  string
		tail  string
		want  string
	}{
		{8, head, tail, "abcdefgh"},
		{7, "abcd", "defg", "abcdefg"},
		{9, head, tail, "abcd\n[... 1 bytes left out ...]\nefgh"},
	} {
		got := output(item{Program: 1, File: "f", End: &ending{How: "exit code 0", Bytes: c.bytes, Head: c.head, Tail: c.tail}})
		if _, text, _ := strings.Cut(got, ":\n"); text != c.want {
			t.Errorf("%d bytes: %q, want %q", c.bytes, text, c.want)
		}
	}
}
