// Command approve is the approve module's example host: one session on a
// scripted model whose programs run on this machine, each held until the
// person approves, edits or rejects it in the page, all behind guard. Run it
// from the repository's root, since its browser test is there:
//
//	go run ./examples/approve [-addr 127.0.0.1:7721] [-dir folder]
//
// It prints a login link. The record and the token are in -dir, so a job
// that waits when the host stops waits again when it starts.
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
	"unicode"

	"github.com/desx/bittle/approve"
	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/guard"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
	"github.com/desx/bittle/web"
	"github.com/desx/bittle/widgets"
)

//go:embed index.html app.js page.css
var page embed.FS

// model writes one program for each message, with the host's done; told
// that the person said no, it ends the task with a program that says why.
func model() host.Model {
	f := backend.NewFake()
	f.More = func(r host.Request) backend.Step {
		last := ""
		if len(r.Messages) > 0 {
			last = r.Messages[len(r.Messages)-1].Text
		}
		switch {
		case r.Kind == "watchdog":
			return backend.Step{Text: "bittle ok"}
		case r.Kind == "compaction":
			return backend.Step{Text: "Nothing to keep."}
		case strings.Contains(last, "the user said no."):
			// The reason, in words only, so it is safe in bash; this program
			// is held too, as every program is.
			_, why, _ := strings.Cut(last, "the user said no.")
			why, _, _ = strings.Cut(why, "\n")
			why = strings.Join(strings.FieldsFunc(why, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
			return backend.Step{Text: fmt.Sprintf("bittle done \"Not run. You said: %s\"", why)}
		}
		return backend.Step{Text: "echo \"hello from the agent\"\nbittle done \"finished\""}
	}
	return f
}

func main() {
	addr := flag.String("addr", "127.0.0.1:7721", "where to listen; port 0 picks a free one")
	dir := flag.String("dir", filepath.Join(os.TempDir(), "bittle-approve-example"), "the folder of the record, the token and the programs")
	flag.Parse()
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		log.Fatal(err)
	}

	a := approve.New(approve.Options{Default: true})
	h, err := host.Open(host.Options{
		File:    filepath.Join(*dir, "sessions.trak"),
		Modules: []host.Module{web.Module(), a.Module()},
		Gate:    a.Gate,
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: model(), Runner: shell.Runner(shell.Options{Workdir: *dir})}, nil
		},
		Logf: log.Printf,
	})
	if err != nil {
		log.Fatal(err)
	}
	defer h.Close()
	if len(h.Sessions()) == 0 {
		if _, err := h.Start("approve"); err != nil {
			log.Fatal(err)
		}
	}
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
	mux.Handle("/api/approve/", http.StripPrefix("/api/approve/", a.Handler(h)))
	mux.Handle("/api/", http.StripPrefix("/api", w))
	mux.Handle("/widgets/", http.StripPrefix("/widgets", widgets.Handler(web.Widgets, approve.Widgets)))
	mux.Handle("/", http.FileServerFS(page))

	log.Printf("http://%s/", l.Addr()) // the browser test reads this line
	fmt.Println(g.URL())
	log.Fatal(http.Serve(l, g.Wrap(mux)))
}
