// Command shell runs a scripted model's programs on this machine through
// shell.Local, and prints what they write and how they end.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
)

// scripted replies from a list, then waits to be stopped.
type scripted struct {
	mu      sync.Mutex
	replies []string
}

func (m *scripted) Chat(ctx context.Context, _ host.Request, part func(string)) (host.Reply, error) {
	m.mu.Lock()
	var text string
	if len(m.replies) > 0 {
		text, m.replies = m.replies[0], m.replies[1:]
	}
	m.mu.Unlock()
	if text == "" {
		<-ctx.Done()
		return host.Reply{}, ctx.Err()
	}
	part(text)
	return host.Reply{Text: text}, nil
}

func main() {
	dir, err := os.MkdirTemp("", "bittle-shell-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	model := &scripted{replies: []string{`echo "hello from $(uname -s), in $PWD"; env | sort | cut -d= -f1 | tr '\n' ' '; echo; bittle done "said hello"`}}
	runner := shell.Runner(shell.Options{Workdir: dir, Folder: ".bittle/1"}) // shell.Local() runs in the home directory
	h, err := host.Open(host.Options{File: filepath.Join(dir, "record.trak"),
		Spec: func(*host.Session) (host.Spec, error) { return host.Spec{Model: model, Runner: runner}, nil }})
	if err != nil {
		log.Fatal(err)
	}
	defer h.Close()
	var said atomic.Bool
	var once sync.Once
	idle := make(chan struct{})
	h.Subscribe(func(e host.Event) {
		switch {
		case e.Kind == "output":
			fmt.Print(e.Text)
		case e.Kind == "done":
			said.Store(true) // the program called done; it ends next
		case e.Kind == "state" && e.Text == "idle" && said.Load():
			once.Do(func() { close(idle) })
		}
	})
	s, err := h.Start("example")
	if err != nil {
		log.Fatal(err)
	}
	s.Send("user", "say hello")
	<-idle
	fmt.Println("the session waits for the person")
}
