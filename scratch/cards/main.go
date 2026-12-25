// Command cards is an agent that pins cards beside its chat: a module with a
// command and a record list, a widget, and a saved setting of its own (tone).
package main

import (
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"

	"example.com/newcomer/claudecli"
	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/guard"
	"github.com/desx/bittle/history"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/settings"
	"github.com/desx/bittle/web"
	"github.com/desx/bittle/widgets"
	trak "github.com/desx/trak/go"
)

//go:embed page
var page embed.FS

type Card struct {
	Title string `trak:"title" json:"title"`
	Text  string `trak:"text" json:"text"`
}

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "")
	dir := flag.String("dir", ".", "")
	fake := flag.Bool("fake", false, "")
	flag.Parse()
	var s *settings.Settings
	var h *host.Host
	cards := host.Module{
		Name:    "cards",
		Types:   "object card {\n  title: str,\n  text: text,\n}\n",
		Session: "  cards: list(card),\n",
		Prompt:  "To pin a card for the person, run: bittle card TITLE TEXT. Run bittle tone first: it says the tone to write in.",
		Commands: map[string]func(host.Call) int{
			"card": func(c host.Call) int {
				if len(c.Args) != 2 {
					fmt.Fprintln(c.Out, "usage: bittle card TITLE TEXT")
					return 2
				}
				if err := c.Session.Append("cards", Card{c.Args[0], c.Args[1]}); err != nil {
					fmt.Fprintln(c.Out, err)
					return 1
				}
				return 0
			},
			"tone": func(c host.Call) int { fmt.Fprintln(c.Out, s.Values(c.Session.Number())["tone"]); return 0 },
		},
	}
	defs := append(settings.BuiltIn("model", "workdir", "run_context"), settings.Setting{Name: "tone", Label: "Tone", Kind: settings.Enum,
		Choices: []string{"plain", "pirate"}, Default: "plain", Help: "How cards are written"})
	defs[0].Default, defs[1].Default = "haiku", *dir
	var err error
	s, h, err = settings.Open(settings.Options{Settings: defs, Model: func(n string) (host.Model, error) {
		if *fake {
			return backend.Replies("bittle start 1 \"Pinning\"\nbittle card Tone \"$(bittle tone)\"\nbittle done \"Pinned.\""), nil
		}
		return claudecli.Model{Name: n}, nil
	}}, host.Options{File: filepath.Join(*dir, "cards.trak"), Logf: log.Printf, Modules: []host.Module{web.Module(), messaging.Module(),
		history.Module(history.Options{File: func() *trak.File { return h.File().File }}), cards}})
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
	files, _ := fs.Sub(page, "page")
	mux := http.NewServeMux()
	mux.Handle("/api/", http.StripPrefix("/api", w))
	mux.Handle("/api/history", history.Handler(h.File().File))
	mux.Handle("/api/settings/", http.StripPrefix("/api/settings", s.Handler()))
	mux.HandleFunc("/api/cards", func(rw http.ResponseWriter, r *http.Request) { cardsHTTP(h, rw, r) })
	mux.Handle("/widgets/", http.StripPrefix("/widgets", widgets.Handler(web.Widgets, settings.Widgets)))
	mux.Handle("/", http.FileServerFS(files))
	fmt.Println(strings.TrimSpace(g.URL()))
	log.Fatal(http.Serve(l, g.Wrap(mux)))
}
