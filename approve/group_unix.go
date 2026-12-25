//go:build unix

package approve

import (
	"os/exec"
	"syscall"
)

// group starts c in a process group of its own and kills the whole group
// when its context ends, so what a wrapper started dies with it.
func group(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
}
