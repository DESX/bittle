// Command connections is the connections module's example host: a page
// with the <bittle-connections> widget behind guard, web for the event
// stream it follows, and a host whose
// sessions ask the model of the connection named by -use. Run it from the
// repository's root, since its browser test is there:
//
//	go run ./examples/connections [-addr 127.0.0.1:7721] [-dir folder] [-fake]
//
// -fake also serves an OpenAI-style endpoint on another loopback port, and
// prints its URL: it takes any bearer token but one that starts with "bad".
// It prints a login link; the definitions and the token are in -dir, the
// logins only in memory.
package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/desx/bittle/connections"
	"github.com/desx/bittle/guard"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
	"github.com/desx/bittle/web"
	"github.com/desx/bittle/widgets"
)

//go:embed index.html page.css
var page embed.FS

type app struct {
	h       *host.Host
	c       *connections.Connections
	handler http.Handler // the page, the widgets and the API, unguarded
}

// build opens the host in dir; its sessions use the connection use.
func build(dir, use string, limits host.Limits, logf func(string, ...any)) (*app, error) {
	c := connections.New(connections.Options{})
	h, err := host.Open(host.Options{
		File:    filepath.Join(dir, "sessions.trak"),
		Modules: []host.Module{c.Module(), web.Module()},
		Spec: func(*host.Session) (host.Spec, error) {
			m, err := c.Model(use)
			return host.Spec{Model: m, Runner: shell.Runner(shell.Options{Workdir: dir}), Limits: limits}, err
		},
		Logf: logf,
	})
	if err != nil {
		return nil, err
	}
	if err := c.Attach(h); err != nil {
		h.Close()
		return nil, err
	}
	mux := http.NewServeMux()
	api := http.StripPrefix("/api", c.Handler())
	mux.Handle("/api/connections", api)
	mux.Handle("/api/connections/", api)
	mux.Handle("/api/", http.StripPrefix("/api", web.New(h, web.Options{}))) // the event stream the widget follows
	mux.Handle("/widgets/", http.StripPrefix("/widgets", widgets.Handler(web.Widgets, connections.Widgets)))
	mux.Handle("/", http.FileServerFS(page))
	return &app{h, c, mux}, nil
}

// fake is an OpenAI-style endpoint for trying the page: any bearer token
// but one that starts with "bad" logs in, and every reply is a short program.
func fake(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || key == "" || strings.HasPrefix(key, "bad") {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"message":"Incorrect API key provided"}}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
		"message": map[string]string{"content": "echo ok\nbittle done ok"}, "finish_reason": "stop"}}}) // bittle is the host's prefix
}

func main() {
	addr := flag.String("addr", "127.0.0.1:7721", "where to listen; port 0 picks a free one")
	dir := flag.String("dir", filepath.Join(os.TempDir(), "bittle-connections-example"), "the folder of the record and the token")
	use := flag.String("use", "main", "the connection that sessions use")
	withFake := flag.Bool("fake", false, "also serve a fake model endpoint on loopback")
	flag.Parse()
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		log.Fatal(err)
	}
	if *withFake {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("fake endpoint http://%s/v1", l.Addr()) // the browser test reads this line
		go http.Serve(l, http.HandlerFunc(fake))
	}
	a, err := build(*dir, *use, host.Limits{}, log.Printf)
	if err != nil {
		log.Fatal(err)
	}
	defer a.h.Close()

	l, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	g, err := guard.New(guard.Options{Addr: l.Addr().String(), File: filepath.Join(*dir, "token")})
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("http://%s/", l.Addr()) // the browser test reads this line
	fmt.Println(g.URL())
	srv := &http.Server{Handler: g.Wrap(a.handler), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.Serve(l))
}
