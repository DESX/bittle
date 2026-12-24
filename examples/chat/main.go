// Command chat is the chat widget's example host: sessions on a scripted
// model, with messaging and history, whose programs run on this machine, and
// a page with the sessions table, the chat, the compose box and the status,
// all behind guard. Run it from the repository's root, since its browser test
// is there:
//
//	go run ./examples/chat [-addr 127.0.0.1:7730] [-dir folder] [-turns 10000]
//
// -turns writes a session of that many turns into a new record first, straight
// through trak, so the chat can be tried at size. It prints a login link; the
// record and the token are in -dir.
//
// The model answers each message with a short job that talks: a start
// message, a chat message from the middle of the program, and done's. A
// message with "slow" in it gets a job of a minute, to stop; one with "fail"
// gets a reply without the start call, which messaging refuses.
package main

import (
	"embed"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/guard"
	"github.com/desx/bittle/history"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/shell"
	"github.com/desx/bittle/web"
	"github.com/desx/bittle/widgets"
	trak "github.com/desx/trak/go"
)

//go:embed index.html app.js page.css
var page embed.FS

const (
	quick = "bittle start 1 \"Working on it\"\nfor i in 1 2 3; do echo \"step $i\"; sleep 0.3; done\n" +
		"bittle chat \"Half way there\"\nsleep 0.3\nbittle done \"Finished: 3 steps\""
	slow    = "bittle start 2 \"A long job\"\nfor i in $(seq 60); do echo \"tick $i\"; sleep 1; done\nbittle done \"The long job is over\""
	refused = "echo no start call"
)

func model() host.Model {
	f := backend.NewFake()
	f.More = func(r host.Request) backend.Step {
		switch r.Kind {
		case "watchdog":
			return backend.Step{Text: "bittle ok"}
		case "compaction":
			return backend.Step{Text: "Nothing to keep."}
		}
		last := ""
		if len(r.Messages) > 0 {
			last = r.Messages[len(r.Messages)-1].Text
		}
		switch {
		case strings.Contains(last, "the start call"): // the problem of a refused reply: answer it
			return backend.Step{Text: "bittle done \"Sorry, that one went wrong.\""}
		case strings.Contains(last, "slow"):
			return backend.Step{Text: slow}
		case strings.Contains(last, "fail"):
			return backend.Step{Text: refused}
		case strings.Contains(last, "user:"):
			return backend.Step{Text: quick, Parts: 3, Every: 50 * time.Millisecond}
		}
		return backend.Step{Text: "bittle done"} // a program's end: nothing more to do
	}
	return f
}

// open makes the record, with a generated session of turns turns if it is
// new, and opens the host on it.
func open(dir string, turns int) (*host.Host, error) {
	file := filepath.Join(dir, "sessions.trak")
	var h *host.Host
	options := host.Options{
		File: file,
		Modules: []host.Module{web.Module(), messaging.Module(),
			history.Module(history.Options{File: func() *trak.File { return h.File().File }})},
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: model(), Runner: shell.Runner(shell.Options{Workdir: dir})}, nil
		},
		Logf: log.Printf,
	}
	_, err := os.Stat(file)
	if turns > 0 && os.IsNotExist(err) {
		began := time.Now()
		if h, err = host.Open(options); err == nil { // the host's own schema
			err = h.Close()
		}
		if err == nil {
			err = generate(file, dir, turns)
		}
		if err != nil {
			return nil, err
		}
		log.Printf("wrote a session of %d turns in %v", turns, time.Since(began).Round(time.Millisecond))
	}
	h, err = host.Open(options)
	return h, err
}

func main() {
	addr := flag.String("addr", "127.0.0.1:7730", "where to listen; port 0 picks a free one")
	dir := flag.String("dir", filepath.Join(os.TempDir(), "bittle-chat-example"), "the folder of the record, the token and the programs")
	turns := flag.Int("turns", 0, "write a session of this many turns into a new record first")
	flag.Parse()
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		log.Fatal(err)
	}
	h, err := open(*dir, *turns)
	if err != nil {
		log.Fatal(err)
	}
	defer h.Close()
	w := web.New(h, web.Options{})
	defer w.Close()

	l, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	g, err := guard.New(guard.Options{Addr: l.Addr().String(), File: filepath.Join(*dir, "token")})
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", http.StripPrefix("/api", w))
	mux.Handle("/api/history", history.Handler(h.File().File)) // where the chat looks by default
	mux.Handle("/widgets/", http.StripPrefix("/widgets", widgets.Handler(web.Widgets)))
	mux.Handle("/", http.FileServerFS(page))

	log.Printf("http://%s/", l.Addr()) // the browser test reads this line
	fmt.Println(g.URL())
	log.Fatal(http.Serve(l, g.Wrap(mux)))
}
