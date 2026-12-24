//go:build unix

package main

import (
	"strings"
	"testing"
)

func TestExample(t *testing.T) {
	var b strings.Builder
	if err := run(&b); err != nil {
		t.Fatal(err)
	}
	want := `user: make notes.txt with 1 to 5
agent (start, program 1): Writing notes.txt
agent (chat, program 1): It has 5 lines.
agent (done, program 1): notes.txt holds 1 to 5.
`
	if b.String() != want {
		t.Errorf("got\n%s\nwant\n%s", b.String(), want)
	}
}
