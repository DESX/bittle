// Command ask answers one question about a folder of files.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"example.com/newcomer/claudecli"
	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/shell"
)

func main() {
	folder := flag.String("folder", ".", "the folder to ask about")
	fake := flag.Bool("fake", false, "a scripted model")
	verbose := flag.Bool("v", false, "print every event")
	flag.Parse()
	dir, err := filepath.Abs(*folder)
	if err != nil {
		log.Fatal(err)
	}
	tmp, _ := os.MkdirTemp("", "ask-")
	defer os.RemoveAll(tmp)
	var model host.Model = claudecli.Model{Name: "haiku"}
	if *fake {
		model = backend.Replies("bittle start 1 \"Looking\"\nbittle done \"There are $(ls | wc -l) files.\"")
	}
	h, err := host.Open(host.Options{
		File: filepath.Join(tmp, "ask.trak"),
		Modules: []host.Module{messaging.Module(), {Name: "ask",
			Prompt: "You answer questions about the files in the current folder. Never change a file. Name the file each fact comes from."}},
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: model, Runner: shell.Runner(shell.Options{Workdir: dir})}, nil
		},
		Logf: log.Printf,
	})
	if err != nil {
		log.Fatal(err)
	}
	defer h.Close()
	over := make(chan struct{}, 1)
	h.Subscribe(func(e host.Event) {
		if *verbose && e.Kind != "part" {
			fmt.Printf("  [%s] %.300q\n", e.Kind, e.Text)
		}
		switch e.Kind {
		case "messages":
			o, err := h.File().Latest().Object(e.Path)
			var m messaging.Message
			if err == nil {
				err = o.Decode(&m)
			}
			fmt.Println(m.Kind+":", m.Text, err)
			if m.Kind == "done" || m.Kind == "blocked" {
				over <- struct{}{}
			}
		case "note":
			fmt.Println("note:", e.Text)
		}
	})
	s, err := h.Start("ask")
	if err != nil {
		log.Fatal(err)
	}
	s.Send("user", flag.Arg(0))
	<-over
}
