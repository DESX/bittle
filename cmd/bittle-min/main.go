//go:build unix

// Command bittle-min is the smallest interactive harness around the kernel.
package main

import (
	"os"

	"github.com/desx/bittle/kernel"
)

func main() { os.Exit(kernel.Main()) }
