//go:build unix

package host

import (
	"testing"
)

// Close returns only once nothing of the host holds the record, so it opens
// again at once: a program start still in flight when Close is called may
// have forked a child that holds a copy of the record's locked file until it
// execs.
func TestOpenAgainAtOnce(t *testing.T) {
	for i := 0; i < 20; i++ {
		r := newRig(t, "echo a; bittle done", "echo b; bittle done")
		h := r.open()
		one, _ := h.Start("one")
		two, _ := h.Start("two")
		two.Send("user", "go")
		one.Send("user", "go")
		h.call(func() {}) // the requests are out; their programs start as Close runs
		h.Close()
		r.open().Close() // fails the test if the record is still locked
	}
}
