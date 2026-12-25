//go:build !unix

package approve

import "os/exec"

// group leaves c as it is: its context's end kills c alone, and WaitDelay
// stops waiting for what c started.
func group(c *exec.Cmd) {}
