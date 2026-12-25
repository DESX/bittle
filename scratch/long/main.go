// Command long starts a long job once, and after a crash says how it went on.
package main

import (
	"flag"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/shell"
)

// The job keeps its place in a file, so running it again goes on.
const job = "bittle start 1 \"Counting to 12\"\ni=$(cat place 2>/dev/null || echo 0)\nwhile [ $i -lt 12 ]; do i=$((i+1)); echo $i > place; echo \"$i $$\" >> log; sleep 1; done\nbittle done \"Counted to $i\""

func main() {
	dir := flag.String("dir", ".", "")
	flag.Parse()
	f := backend.NewFake()
	f.More = func(r host.Request) backend.Step {
		last := r.Messages[len(r.Messages)-1].Text
		fmt.Printf("--- %s prompt\n%s\n---\n", r.Kind, last)
		if r.Kind == "watchdog" {
			return backend.Step{Text: "bittle ok"}
		}
		if strings.Contains(last, "exit code 0") {
			return backend.Step{Text: "bittle done"}
		}
		return backend.Step{Text: job}
	}
	h, err := host.Open(host.Options{File: filepath.Join(*dir, "long.trak"), Modules: []host.Module{messaging.Module()}, Logf: log.Printf,
		Spec: func(s *host.Session) (host.Spec, error) {
			return host.Spec{Model: f, Runner: shell.Runner(shell.Options{Workdir: *dir, Folder: fmt.Sprintf(".bittle/s%d", s.Number())})}, nil
		}})
	if err != nil {
		log.Fatal(err)
	}
	defer h.Close()
	over := make(chan struct{}, 1)
	h.Subscribe(func(e host.Event) {
		if e.Kind == "state" || e.Kind == "note" || e.Kind == "done" {
			fmt.Println(e.Kind, e.Text)
		}
		if e.Kind == "done" {
			over <- struct{}{}
		}
	})
	if len(h.Sessions()) == 0 {
		s, err := h.Start("long")
		if err != nil {
			log.Fatal(err)
		}
		s.Send("user", "count to 12")
	}
	select {
	case <-over:
	case <-time.After(40 * time.Second):
		fmt.Println("gave up")
	}
}
