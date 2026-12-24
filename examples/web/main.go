// Command web is the web module's example host: sessions on a scripted model
// whose programs run on this machine, a page with the sessions table, the
// status widget and a send box, all behind guard. Run it from the
// repository's root, since it serves widgets/ from there:
//
//	go run ./examples/web [-addr 127.0.0.1:7720] [-dir folder]
//
// It prints a login link; the record, the token and the programs' folder are
// in -dir, so a restart keeps the sessions and an open page's login.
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
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/guard"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
	"github.com/desx/bittle/web"
)

//go:embed index.html app.js page.css
var page embed.FS

// program is what the model writes, whatever it is asked: a few seconds of
// work, so the page can show it running and stop it.
const program = "for i in 1 2 3 4 5; do echo \"step $i\"; sleep 1; done\nbittle done \"finished\""

func model() host.Model {
	f := backend.NewFake()
	f.More = func(r host.Request) backend.Step {
		switch r.Kind {
		case "watchdog":
			return backend.Step{Text: "bittle ok"}
		case "compaction":
			return backend.Step{Text: "Nothing to keep."}
		}
		return backend.Step{Text: program, Parts: 4, Every: 150 * time.Millisecond}
	}
	return f
}

func main() {
	addr := flag.String("addr", "127.0.0.1:7720", "where to listen; port 0 picks a free one")
	dir := flag.String("dir", filepath.Join(os.TempDir(), "bittle-web-example"), "the folder of the record, the token and the programs")
	widgets := flag.String("widgets", "widgets", "the folder of table.js and bittle.css")
	flag.Parse()
	if _, err := os.Stat(filepath.Join(*widgets, "table.js")); err != nil {
		log.Fatalf("no widgets in %s: run this from the repository's root, or give -widgets", *widgets)
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		log.Fatal(err)
	}

	h, err := host.Open(host.Options{
		File:    filepath.Join(*dir, "sessions.trak"),
		Modules: []host.Module{web.Module()},
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: model(), Runner: shell.Runner(shell.Options{Workdir: *dir})}, nil
		},
		Logf: log.Printf,
	})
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
	mux.Handle("/widgets/client.js", http.StripPrefix("/widgets/", http.FileServerFS(web.Widgets)))
	mux.Handle("/widgets/status.js", http.StripPrefix("/widgets/", http.FileServerFS(web.Widgets)))
	mux.Handle("/widgets/", http.StripPrefix("/widgets/", http.FileServer(http.Dir(*widgets))))
	mux.Handle("/", http.FileServerFS(page))

	log.Printf("http://%s/", l.Addr()) // the browser test reads this line
	fmt.Println(g.URL())
	log.Fatal(http.Serve(l, g.Wrap(mux)))
}
