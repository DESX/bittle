// Command bittle is the engine's command line. It talks to a running engine,
// runs scenario files, generates big files, and can serve the engine with a
// bare test page. `bittle term` is the minimal terminal harness (package term).
package main

import (
	"os"

	"github.com/desx/bittle"
	"github.com/desx/bittle/cli"
)

func main() {
	bittle.AskpassMain()
	if len(os.Args) > 1 && os.Args[1] == "term" {
		os.Exit(termMain(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(cli.Main(bittle.Config{File: os.Getenv("BITTLE_FILE")}, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
