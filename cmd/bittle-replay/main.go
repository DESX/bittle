// Command bittle-replay replays recorded sessions through the current kernel
// and prints the first step of each session where the kernel now decides
// otherwise than it did. It exits 1 if a session differs, 2 on an error.
//
//	bittle-replay [-grace 5s] [-silence 2m] ... FILE.trak ...
//
// The kernel's settings are not in the record: give the ones the sessions ran
// with, as the host's Limits (zero is the host's default). docs/REPLAY.md says
// what to do when a difference is meant.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/desx/bittle/host"
	"github.com/desx/bittle/kernel"
	"github.com/desx/bittle/replay"
)

func main() {
	var l host.Limits
	flag.DurationVar(&l.Grace, "grace", 0, "inbox grace (default 5s)")
	flag.DurationVar(&l.Silence, "silence", 0, "reply silence (default 2m)")
	flag.DurationVar(&l.Retry, "retry", 0, "retry wait (default 10s)")
	flag.DurationVar(&l.Watchdog, "watchdog", 0, "first look at a job (default 1m)")
	flag.DurationVar(&l.WatchdogMin, "watchdog-min", 0, "least look the model may set (default 5s)")
	flag.DurationVar(&l.WatchdogMax, "watchdog-max", 0, "most look the model may set (default 30m)")
	flag.DurationVar(&l.Program, "watchdog-program", 0, "a watchdog program's time (default 20s)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: bittle-replay [flags] FILE.trak ...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	set := replay.FromLimits(l)
	code := 0
	for _, file := range flag.Args() {
		r, err := replay.File(file, replay.Options{Settings: func(int) kernel.Settings { return set }})
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", file, err)
			code = 2
			continue
		}
		for _, d := range r.Diffs {
			fmt.Print(d, "\n")
		}
		fmt.Println(r.Summary())
		if len(r.Diffs) > 0 && code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
