// Command settings is the settings module's example host: sessions on a
// scripted model whose programs run on this machine, with the defaults and
// global editors, the new-session form, and a session's own editor, its
// status and a send box, all behind guard. Run it from the repository's
// root, since its browser test is there:
//
//	go run ./examples/settings [-addr 127.0.0.1:7721] [-dir folder]
//
// It prints a login link. The model's program says the reply cap it was
// asked with, so a change to max_tokens shows in the next program.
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
	"github.com/desx/bittle/settings"
	"github.com/desx/bittle/web"
	"github.com/desx/bittle/widgets"
)

//go:embed index.html app.js page.css
var page embed.FS

// model answers every request; an operational program shows its MaxTokens
// on its first line, which the status widget shows while it runs.
func model() host.Model {
	f := backend.NewFake()
	f.More = func(r host.Request) backend.Step {
		switch r.Kind {
		case "watchdog":
			return backend.Step{Text: "bittle ok"}
		case "compaction":
			return backend.Step{Text: "Nothing to keep."}
		}
		return backend.Step{Text: fmt.Sprintf("# max_tokens=%d\nfor i in 1 2 3; do echo \"step $i\"; sleep 1; done\nbittle done", r.MaxTokens),
			Parts: 2, Every: 50 * time.Millisecond}
	}
	return f
}

func main() {
	addr := flag.String("addr", "127.0.0.1:7721", "where to listen; port 0 picks a free one")
	dir := flag.String("dir", filepath.Join(os.TempDir(), "bittle-settings-example"), "the folder of the record, the token and the programs")
	flag.Parse()
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		log.Fatal(err)
	}

	models := map[string]host.Model{"fake": model(), "other": model()}
	defs := append(settings.BuiltIn("model", "run_context", "workdir", "max_tokens", "shown", "watchdog", "silence", "compact_at"),
		settings.BuiltIn("bash")...)
	defs[0].Default, defs[2].Default = "fake", *dir
	s, h, err := settings.Open(settings.Options{
		Settings: defs,
		Model: func(name string) (host.Model, error) {
			if m := models[name]; m != nil {
				return m, nil
			}
			return nil, fmt.Errorf("no model connection %q; there are fake and other", name)
		},
	}, host.Options{File: filepath.Join(*dir, "sessions.trak"), Modules: []host.Module{web.Module()}, Logf: log.Printf})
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
	mux.Handle("/api/settings/", http.StripPrefix("/api/settings", s.Handler()))
	mux.Handle("/widgets/", http.StripPrefix("/widgets", widgets.Handler(web.Widgets, settings.Widgets)))
	mux.Handle("/", http.FileServerFS(page))

	log.Printf("http://%s/", l.Addr()) // the browser test reads this line
	fmt.Println(g.URL())
	log.Fatal(http.Serve(l, g.Wrap(mux)))
}
