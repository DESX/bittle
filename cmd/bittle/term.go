package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/term"
)

// termOptions reads the flags of `bittle term`. A key is never a flag: it
// comes from a variable or a file, read again at each request.
func termOptions(args []string, errOut io.Writer) (term.Options, error) {
	fs := flag.NewFlagSet("term", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() {
		fmt.Fprint(errOut, "usage: bittle term [flags]\n\n"+term.Help+"\nFlags:\n")
		fs.PrintDefaults()
	}
	url := fs.String("url", "http://127.0.0.1:11434/v1", "the OpenAI-style endpoint, up to its version")
	model := fs.String("model", "", "the model's name; empty: none is sent")
	effort := fs.String("reasoning", "", `sent as reasoning_effort, such as "none" for a model that thinks for minutes before it answers; empty: not sent`)
	keyEnv := fs.String("key-env", "", "the environment variable that holds the key; none: no key")
	keyFile := fs.String("key-file", "", "or the file that holds it")
	file := fs.String("file", ".bittle/term.trak", "the record of every session")
	dir := fs.String("dir", "", "where programs start; empty: the current directory")
	msg := fs.Bool("messaging", true, "the start call: the agent's messages to you, in every reply")
	maxTokens := fs.Int("max-tokens", 0, "the most tokens of one reply; 0: no cap")
	window := fs.Int("context", 0, "tokens of context before the model's notes replace it; 0: 100000, -1: never")
	if err := fs.Parse(args); err != nil {
		return term.Options{}, shown{err} // the flag package printed it
	}
	if fs.NArg() > 0 {
		return term.Options{}, fmt.Errorf("term takes no arguments, only flags: %q", fs.Args())
	}
	if *keyEnv != "" && *keyFile != "" {
		return term.Options{}, errors.New("give -key-env or -key-file, not both")
	}
	ho := backend.HTTPOptions{URL: *url, Model: *model, KeyEnv: *keyEnv, KeyFile: *keyFile}
	if *effort != "" {
		ho.Body = map[string]any{"reasoning_effort": *effort}
	}
	m, err := backend.NewHTTP(ho)
	if err != nil {
		return term.Options{}, err
	}
	return term.Options{File: *file, Model: m, Dir: *dir, Messaging: *msg,
		Limits: host.Limits{MaxTokens: *maxTokens, Context: *window}}, nil
}

// shown is an error already printed.
type shown struct{ error }

func (e shown) Unwrap() error { return e.error }

// termMain runs `bittle term` on the terminal. Ctrl-C leaves, as :quit does.
func termMain(args []string, in io.Reader, out, errOut io.Writer) int {
	o, err := termOptions(args, errOut)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		if !errors.As(err, new(shown)) {
			fmt.Fprintln(errOut, err)
		}
		return 2
	}
	o.In, o.Out = in, out
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := term.Run(ctx, o); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}
