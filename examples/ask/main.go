// Command ask answers one question about the files in a folder.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/shell"
)

func main() {
	folder := flag.String("folder", ".", "the folder to ask about")
	url := flag.String("url", "", "a chat-completions endpoint, up to its version; without it a scripted model answers")
	name := flag.String("model", "", "the model's name")
	keyEnv := flag.String("key-env", "", "the environment variable that holds the key, if the endpoint needs one")
	effort := flag.String("reasoning", "", `sent as reasoning_effort, such as "none"; empty: not sent`)
	flag.Parse()
	if flag.NArg() != 1 {
		log.Fatal(`give one question in quotes, after the flags: ask -folder DIR "How many files are here?"`)
	}
	dir, err := filepath.Abs(*folder)
	check(err)
	check(os.MkdirAll(filepath.Join(dir, ".bittle"), 0o700))
	h, err := host.Open(host.Options{
		File: filepath.Join(dir, ".bittle", "ask.trak"), // every session is kept here
		Modules: []host.Module{messaging.Module(), {Name: "ask",
			Prompt: "You answer questions about the files in the current folder. Never change a file. Name the file each fact comes from."}},
		Spec: func(s *host.Session) (host.Spec, error) { // what this session runs with
			own := fmt.Sprintf(".bittle/s%d", s.Number()) // the runner's files: a folder for each session
			spec := host.Spec{Runner: shell.Runner(shell.Options{Workdir: dir, Folder: own})}
			if *url == "" {
				spec.Model = backend.Replies("bittle start 1 \"Looking\"\nbittle done \"There are $(ls | wc -l) files.\"")
				return spec, nil
			}
			o := backend.HTTPOptions{URL: *url, Model: *name, KeyEnv: *keyEnv}
			if *effort != "" {
				o.Body = map[string]any{"reasoning_effort": *effort}
			}
			model, err := backend.NewHTTP(o)
			spec.Model = model
			return spec, err
		},
	})
	check(err)
	defer h.Close()
	for _, old := range h.Sessions() {
		old.Stop() // a question that was interrupted would go on
	}
	s, err := h.Start("ask")
	check(err)
	over := make(chan bool)
	h.Subscribe(func(e host.Event) {
		switch {
		case e.Session != s.Number():
		case e.Kind == "messages": // the agent's words for the person
			var m messaging.Message
			o, err := h.File().Latest().Object(e.Path)
			check(err)
			check(o.Decode(&m))
			fmt.Printf("%s: %s\n", m.Kind, m.Text)
		case e.Kind == "note": // the host's, such as a model that can't be reached
			fmt.Println("note:", e.Text)
		case e.Kind == "state" && (e.Text == "idle" || e.Text == "broken"):
			close(over)
		}
	})
	s.Send("user", flag.Arg(0))
	<-over
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
