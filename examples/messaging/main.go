// Command messaging runs a scripted model through host, shell and messaging,
// and prints the agent's messages as they come, as a chat window would.
package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/shell"
)

func main() {
	if err := run(os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func run(w io.Writer) error {
	dir, err := os.MkdirTemp("", "bittle-messaging-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	model := backend.Replies(
		// Refused: it has no start call. The model is told why, and tries again.
		"seq 1 5 > notes.txt",
		"bittle start 1 \"Writing notes.txt\"\nseq 1 5 > notes.txt\nbittle chat \"It has $(wc -l < notes.txt) lines.\"\nbittle done \"notes.txt holds 1 to 5.\"",
	)
	defer model.Close()
	runner := shell.Runner(shell.Options{Workdir: dir, Folder: ".bittle/1"}) // shell.Local() runs in the home directory
	h, err := host.Open(host.Options{
		File:    filepath.Join(dir, "record.trak"),
		Modules: []host.Module{messaging.Module()},
		Spec:    func(*host.Session) (host.Spec, error) { return host.Spec{Model: model, Runner: runner}, nil },
	})
	if err != nil {
		return err
	}
	defer h.Close()
	over := make(chan struct{})
	h.Subscribe(func(e host.Event) {
		if e.Kind != "messages" {
			return
		}
		o, err := h.File().Latest().Object(e.Path)
		var m messaging.Message
		if err == nil {
			err = o.Decode(&m)
		}
		if err != nil {
			fmt.Fprintln(w, "can't read a message:", err)
			return
		}
		fmt.Fprintf(w, "%s (%s, program %d): %s\n", m.Who, m.Kind, m.Program, m.Text)
		if m.Kind == "done" || m.Kind == "blocked" {
			close(over)
		}
	})
	s, err := h.Start("example")
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "user: make notes.txt with 1 to 5")
	s.Send("user", "make notes.txt with 1 to 5")
	<-over
	return nil
}
