// Command local runs one program through shell.Local().
package main

import (
	"log"
	"os"
	"path/filepath"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
)

func main() {
	tmp, _ := os.MkdirTemp("", "local-")
	defer os.RemoveAll(tmp)
	h, err := host.Open(host.Options{File: filepath.Join(tmp, "r.trak"), Spec: func(*host.Session) (host.Spec, error) {
		return host.Spec{Model: backend.Replies("echo hi; bittle done"), Runner: shell.Local()}, nil
	}})
	if err != nil {
		log.Fatal(err)
	}
	defer h.Close()
	over := make(chan struct{}, 1)
	h.Subscribe(func(e host.Event) {
		if e.Kind == "done" {
			over <- struct{}{}
		}
	})
	s, _ := h.Start("x")
	s.Send("user", "go")
	<-over
}
