// Command tunnel is the tunnel module's example host: a page with the
// tunnels widget, on loopback, behind bittle's guard; the widgets come from
// widgets.Handler, with web's client.js and frame.js:
//
//	go run ./examples/tunnel -known-hosts ~/.ssh/known_hosts [-open me@box:8080]
//	go run ./examples/tunnel -demo    # no ssh: a local page stands in for the far end
//
// browser.mjs, beside it, is the isolation check: a hostile tunnel page
// against the application, the other tunnels and the person's loopback.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/desx/bittle/frame"
	"github.com/desx/bittle/guard"
	"github.com/desx/bittle/tunnel"
	"github.com/desx/bittle/web"
	"github.com/desx/bittle/widgets"
)

// Page is the example's page: tunnel's widget, under web's base /api/.
const Page = `<!DOCTYPE html><meta charset="utf-8"><title>tunnels</title>
<meta name="bittle-base" content="/api/">
<link rel="stylesheet" href="/widgets/bittle.css">
<link rel="stylesheet" href="/widgets/tunnels.css">
<script type="module" src="/widgets/frame.js"></script>
<script type="module" src="/widgets/tunnels.js"></script>
<bittle-tunnels></bittle-tunnels>`

func main() {
	known := flag.String("known-hosts", "", "the known-hosts file for ssh")
	open := flag.String("open", "", "a tunnel to open at once: TARGET:PORT")
	demo := flag.Bool("demo", false, "serve a local page instead of running ssh")
	flag.Parse()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	// Only the application's page may frame a tunnel.
	o := tunnel.Options{KnownHosts: *known, Logf: log.Printf,
		Ancestors: []string{"http://127.0.0.1:" + port, "http://localhost:" + port}}
	if *demo {
		o.Forward = farEnd
	}
	ts, err := tunnel.New(o)
	if err != nil {
		log.Fatal(err)
	}
	defer ts.CloseAll()
	if *demo && *open == "" {
		*open = "demo@localhost:80"
	}
	if i := strings.LastIndex(*open, ":"); i > 0 {
		if _, err := ts.Open((*open)[:i], (*open)[i+1:], "", false); err != nil {
			log.Fatal(err)
		}
	}

	mux := http.NewServeMux()
	mux.Handle("/api/tunnel/", http.StripPrefix("/api/tunnel", ts.Handler()))
	mux.Handle("/widgets/", http.StripPrefix("/widgets", widgets.Handler(web.Widgets, frame.Widgets, tunnel.Widgets)))
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, Page) })

	// The application's guard: a one-time login link, Host, Origin and
	// Sec-Fetch-Site checks, and a CSP whose frame-src is the tunnels' origins.
	g, err := guard.New(guard.Options{Addr: ln.Addr().String(), Frames: ts.Origins})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("open", g.URL())
	log.Fatal(http.Serve(ln, g.Wrap(mux)))
}

// farEnd stands in for ssh: it serves a small page on the tunnel's socket.
func farEnd(ctx context.Context, socket string, _, _ []string, _ *bytes.Buffer) error {
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "<h1>The far end</h1><p>%s %s, cookies: %q</p>", r.Method, r.URL.Path, r.Header.Get("Cookie"))
	})}
	go func() { <-ctx.Done(); s.Close() }()
	s.Serve(ln)
	os.Remove(socket)
	return ctx.Err()
}
