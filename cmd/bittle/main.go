// Command bittle is Bittle's own application:
//
//	bittle serve [-data FILE] [-addr HOST:PORT] [-token T]   the page and its API
//	bittle [-data FILE] list|start|send|show|follow|stop|link ...  the command line, a client of serve
//	bittle term [flags]   the terminal harness (package term), for trying models
//	bittle askpass   what ssh runs to ask the person (secret's helper)
//
// -data is the record; the token file is next to it, FILE.token.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/desx/bittle/cli"
	"github.com/desx/bittle/secret"
)

const usage = `usage:
  bittle serve [-data FILE] [-addr HOST:PORT] [-token T]   serve the page; prints a login link
  bittle [-data FILE] COMMAND ...                           talk to a running serve
  bittle term [-url U -model M ...]                         the terminal harness, for trying models
  bittle askpass                                            secret's helper: ssh runs it, not a person
`

func main() {
	secret.Main() // first: when ssh runs this binary as its askpass, that is all it does
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	data := ""
	if len(args) >= 2 && (args[0] == "-data" || args[0] == "--data") {
		data, args = args[1], args[2:]
	}
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		fmt.Fprintf(os.Stderr, cli.Usage+"\n", "bittle")
		return 2
	}
	switch cmd := args[0]; {
	case cmd == "serve":
		return serve(args[1:])
	case cmd == "term":
		return termMain(args[1:], os.Stdin, os.Stdout, os.Stderr)
	case cmd == "askpass":
		// secret.Main has returned, so ssh did not start this.
		fmt.Fprintln(os.Stderr, "bittle askpass: ssh runs this to ask the person through bittle serve's page; it does nothing on its own")
		return 2
	case slices.Contains(cli.Commands, cmd):
		if data == "" {
			data = defaultData()
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return cli.Run(ctx, cli.Options{File: data + ".token"}, args, os.Stdin, os.Stdout, os.Stderr)
	case cmd == "help" || cmd == "-h" || cmd == "-help" || cmd == "--help":
		fmt.Print(usage)
		fmt.Printf(cli.Usage+"\n", "bittle")
		return 0
	}
	fmt.Fprintf(os.Stderr, "bittle: unknown command %q\n%s", args[0], usage)
	return 2
}

// defaultData is the record in this user's config folder.
func defaultData() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "bittle", "bittle.trak")
}
