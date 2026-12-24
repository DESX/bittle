// Command bittle is the engine's command line. It talks to a running engine,
// runs scenario files, generates big files, and can serve the engine with a
// bare test page.
package main

import (
	"os"

	"github.com/desx/bittle"
	cli "github.com/desx/bittle/legacy/cli"
)

func main() {
	bittle.AskpassMain()
	os.Exit(cli.Main(bittle.Config{File: os.Getenv("BITTLE_FILE")}, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
