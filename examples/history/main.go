// Command history runs a scripted model whose program calls
// `bittle history user`, and prints what the program printed: the user's
// own words, one line each, from the record.
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/history"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
	trak "github.com/desx/trak/go"
)

func main() {
	dir, err := os.MkdirTemp("", "bittle-history-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	model := backend.Replies(
		`echo "noted"; bittle done`,
		`echo "What you said so far:"; bittle history user; bittle done`)
	runner := shell.Runner(shell.Options{Workdir: dir, Folder: ".bittle/1"})
	var h *host.Host
	h, err = host.Open(host.Options{File: filepath.Join(dir, "record.trak"),
		Modules: []host.Module{history.Module(history.Options{File: func() *trak.File { return h.File().File }})},
		Spec:    func(*host.Session) (host.Spec, error) { return host.Spec{Model: model, Runner: runner}, nil }})
	if err != nil {
		log.Fatal(err)
	}
	defer h.Close()
	var said atomic.Bool
	var mu sync.Mutex
	idle := sync.NewCond(&mu)
	h.Subscribe(func(e host.Event) {
		switch {
		case e.Kind == "output" && e.Program == 2:
			fmt.Print(e.Text)
		case e.Kind == "done":
			said.Store(true)
		case e.Kind == "state" && e.Text == "idle" && said.Load():
			mu.Lock()
			said.Store(false)
			idle.Broadcast()
			mu.Unlock()
		}
	})
	s, err := h.Start("example")
	if err != nil {
		log.Fatal(err)
	}
	for _, text := range []string{"the build fails on line 3\nplease look", "and keep the old name"} {
		mu.Lock()
		s.Send("user", text)
		idle.Wait()
		mu.Unlock()
	}
}
