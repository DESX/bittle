// Command tunnel is the tunnel module's example host: a page with the
// tunnels widget, on loopback, behind a token. Run it from the repository's
// root, since it serves web/widgets/client.js from there:
//
//	go run ./examples/tunnel -known-hosts ~/.ssh/known_hosts [-open me@box:8080]
//	go run ./examples/tunnel -demo    # no ssh: a local page stands in for the far end
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/desx/bittle/frame"
	"github.com/desx/bittle/tunnel"
)

const page = `<!DOCTYPE html><meta charset="utf-8"><title>tunnels</title>
<script type="module" src="widgets/frame.js"></script>
<script type="module" src="widgets/tunnels.js"></script>
<bittle-tunnels api="api/tunnel/"></bittle-tunnels>`

func main() {
	known := flag.String("known-hosts", "", "the known-hosts file for ssh")
	open := flag.String("open", "", "a tunnel to open at once: TARGET:PORT")
	demo := flag.Bool("demo", false, "serve a local page instead of running ssh")
	widgets := flag.String("widgets", "web/widgets", "the folder of client.js and bittle.css")
	flag.Parse()

	o := tunnel.Options{KnownHosts: *known, Logf: log.Printf}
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
	mux.Handle("/widgets/tunnels.js", http.StripPrefix("/widgets/", http.FileServerFS(tunnel.Widgets)))
	mux.Handle("/widgets/frame.js", http.StripPrefix("/widgets/", http.FileServerFS(frame.Widgets)))
	mux.Handle("/widgets/", http.StripPrefix("/widgets/", http.FileServer(http.Dir(*widgets))))
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, page) })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	token := make([]byte, 16)
	rand.Read(token)
	key := hex.EncodeToString(token)
	fmt.Printf("open http://%s/?token=%s\n", ln.Addr(), key)
	log.Fatal(http.Serve(ln, guard(key, ln.Addr().String(), ts, mux)))
}

// guard is a small stand-in for the guard module: a token in a cookie, the
// Host, and the headers that keep tunnels' pages out of the application.
func guard(key, host string, ts *tunnel.Tunnels, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") == key {
			http.SetCookie(w, &http.Cookie{Name: "guard", Value: key, HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		c, err := r.Cookie("guard")
		if r.Host != host || err != nil || subtle.ConstantTimeCompare([]byte(c.Value), []byte(key)) != 1 ||
			r.Method != "GET" && r.Header.Get("Origin") != "http://"+host {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		frames := "'none'"
		if o := ts.Origins(); len(o) > 0 {
			frames = strings.Join(o, " ")
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; frame-src "+frames)
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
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
