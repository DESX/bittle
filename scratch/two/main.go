// Command two runs two sessions at once in one folder, with a runner Folder or without.
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
)

func main() {
	dir, _ := os.MkdirTemp("", "two-")
	defer os.RemoveAll(dir)
	own := len(os.Args) > 1
	h, err := host.Open(host.Options{File: filepath.Join(dir, "r.trak"), Logf: log.Printf,
		Spec: func(s *host.Session) (host.Spec, error) {
			o := shell.Options{Workdir: dir}
			if own {
				o.Folder = fmt.Sprintf(".bittle/s%d", s.Number())
			}
			f := backend.Replies("for i in 1 2 3 4; do echo $i; sleep 1; done; echo finished; bittle done ok")
			return host.Spec{Model: f, Runner: shell.Runner(o)}, nil
		}})
	if err != nil {
		log.Fatal(err)
	}
	defer h.Close()
	h.Subscribe(func(e host.Event) {
		if e.Kind == "output" || e.Kind == "done" || e.Kind == "note" || e.Kind == "programs.0.end" {
			t := e.Text
			if e.Kind == "programs.0.end" {
				o, err := h.File().Latest().Object(e.Path)
				if err == nil {
					v, _ := o.Values()
					t = fmt.Sprint(v)
				}
			}
			fmt.Printf("session %d %s %q\n", e.Session, e.Kind, t)
		}
	})
	for i := 0; i < 2; i++ {
		s, err := h.Start("x")
		if err != nil {
			log.Fatal(err)
		}
		s.Send("user", "go")
		time.Sleep(1500 * time.Millisecond)
	}
	time.Sleep(5 * time.Second)
}
