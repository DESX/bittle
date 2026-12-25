// Command restart shows a job that survives kill -9. A scripted model starts
// a program that counts, a number a second. Kill this command while it counts
// and run it again: the host ends what is left of the program, tells the
// model, and asks it what to do next; the model runs the program again, which
// goes on where its file ends.
//
//	go run ./examples/restart [-dir folder] [-to 12]
//
// It prints its process id and each prompt the model gets. The record and the
// count are in -dir.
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

// job keeps its place in the file it writes, so running it again goes on.
const job = `bittle start 1 "Counting to %[1]d"
touch count.txt
i=$(wc -l < count.txt)
echo "going on from $i"
while [ $i -lt %[1]d ]; do sleep 1; i=$((i+1)); echo $i >> count.txt; done
bittle done "Counted to $i"`

func main() {
	dir := flag.String("dir", "restart-example", "the folder of the record and the count")
	to := flag.Int("to", 12, "count to this")
	flag.Parse()
	check(os.MkdirAll(*dir, 0o700))
	model := backend.NewFake()
	model.More = func(r host.Request) backend.Step {
		fmt.Printf("--- the model is asked (%s):\n%s\n---\n", r.Kind, r.Messages[len(r.Messages)-1].Text)
		if r.Kind == "watchdog" { // a look at the running program: let it go on
			return backend.Step{Text: "bittle ok"}
		}
		return backend.Step{Text: fmt.Sprintf(job, *to)}
	}
	h, err := host.Open(host.Options{
		File:    filepath.Join(*dir, "restart.trak"),
		Modules: []host.Module{messaging.Module()},
		Spec: func(s *host.Session) (host.Spec, error) {
			own := fmt.Sprintf(".bittle/s%d", s.Number())
			return host.Spec{Model: model, Runner: shell.Runner(shell.Options{Workdir: *dir, Folder: own})}, nil
		},
	})
	check(err)
	defer h.Close()
	fmt.Println("process", os.Getpid())
	over := make(chan bool)
	h.Subscribe(func(e host.Event) {
		switch {
		case e.Kind == "done":
			fmt.Println("done:", e.Text)
		case e.Kind == "note":
			fmt.Println("note:", e.Text)
		case e.Kind == "state" && (e.Text == "idle" || e.Text == "broken"):
			close(over)
		}
	})
	if len(h.Sessions()) == 0 { // a new record; an old one goes on by itself
		s, err := h.Start("count")
		check(err)
		s.Send("user", fmt.Sprintf("count to %d", *to))
	} else if h.Session(1).State() == "idle" {
		fmt.Printf("the job is over; delete %s to start again\n", *dir)
		return
	}
	<-over
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
