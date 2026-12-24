// Command check is the application that examples/tunnel/browser.mjs attacks:
// the example's page behind guard, with three tunnels and no ssh. "evil"
// serves a hostile page, "victim" a far end that records what it gets and
// sets a cookie, and "pend" is the agent's pending tunnel to
// 169.254.169.254:80. It prints one JSON line: the application's address,
// a door for the check (state, login links, the agent's commands) and the
// tunnels' origins.
package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/desx/bittle/frame"
	"github.com/desx/bittle/guard"
	"github.com/desx/bittle/tunnel"
	"github.com/desx/bittle/web"
	"github.com/desx/bittle/widgets"
)

const hostile = `<!doctype html><title>hostile</title><h1>far end</h1>`

// page is the example's page (examples/tunnel).
const page = `<!DOCTYPE html><meta charset="utf-8"><title>app</title>
<meta name="bittle-base" content="/api/">
<link rel="stylesheet" href="/widgets/bittle.css">
<link rel="stylesheet" href="/widgets/tunnels.css">
<script type="module" src="/widgets/frame.js"></script>
<script type="module" src="/widgets/tunnels.js"></script>
<bittle-tunnels></bittle-tunnels>`

// accept is a websocket's answer to its key.
func accept(key string) string {
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(h[:])
}

var (
	mu   sync.Mutex
	hits = map[string]int{} // what reached the application's own handlers
	seen = []string{}       // what the victim's far end got
)

// far stands in for ssh: it serves a far end on the socket.
func far(ctx context.Context, socket string, args, _ []string, _ *bytes.Buffer) error {
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	evil := strings.HasSuffix(args[len(args)-3], ":6666") // -L socket:remote -- target
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !evil {
			mu.Lock()
			seen = append(seen, r.Method+" "+r.URL.Path+" cookie="+r.Header.Get("Cookie"))
			mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "victim", Path: "/"})
			fmt.Fprintf(w, "<!doctype html><title>victim</title><p id=c>%s</p>", r.Header.Get("Cookie"))
			return
		}
		switch r.URL.Path {
		case "/ws": // echoes after the upgrade
			c, rw, _ := w.(http.Hijacker).Hijack()
			defer c.Close()
			key := r.Header.Get("Sec-Websocket-Key")
			rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
				accept(key) + "\r\n\r\n")
			rw.Flush()
			io.Copy(io.Discard, rw)
		case "/setcookies":
			w.Header().Add("Set-Cookie", "hdr=1; Domain=localhost; Path=/")
			w.Header().Add("Set-Cookie", "=bittle-tunnel=nameless; Path=/")
			io.WriteString(w, "ok")
		default:
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, hostile)
		}
	})}
	go func() { <-ctx.Done(); s.Close() }()
	s.Serve(ln)
	os.Remove(socket)
	return ctx.Err()
}

func main() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ts, err := tunnel.New(tunnel.Options{Forward: far,
		Ancestors: []string{"http://127.0.0.1:" + port, "http://localhost:" + port}})
	if err != nil {
		panic(err)
	}
	defer ts.CloseAll()
	evil, _ := ts.Open("me@box", "6666", "evil", false)
	victim, _ := ts.Open("me@box", "7777", "victim", false)
	if _, err := ts.Open("me@box", "169.254.169.254:80", "pend", true); err != nil {
		panic(err)
	}

	g, err := guard.New(guard.Options{Addr: ln.Addr().String(), Frames: ts.Origins})
	if err != nil {
		panic(err)
	}
	hit := func(k string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits[k+" "+r.Method]++
			mu.Unlock()
			io.WriteString(w, "APP-SECRET")
		}
	}
	mux := http.NewServeMux()
	mux.Handle("/api/tunnel/", http.StripPrefix("/api/tunnel", ts.Handler()))
	mux.Handle("/api/secret", hit("secret"))
	mux.Handle("/api/ws", hit("ws"))
	mux.Handle("/widgets/", http.StripPrefix("/widgets", widgets.Handler(web.Widgets, frame.Widgets, tunnel.Widgets)))
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, page)
	})
	go http.Serve(ln, g.Wrap(mux))

	// The check's own door, on another port: nothing of the application's.
	dl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	dm := http.NewServeMux()
	dm.HandleFunc("/state", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"tunnels": ts.List(), "hits": hits, "seen": seen})
	})
	dm.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		for _, t := range ts.List() {
			if t.Name == r.URL.Query().Get("name") {
				u, err := ts.Login(tunnel.Ref{ID: t.ID, Target: t.Target, Remote: t.Remote})
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
				}
				io.WriteString(w, u)
			}
		}
	})
	dm.HandleFunc("/applink", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, g.URL()) })
	dm.HandleFunc("/agent", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%d ", ts.Command(strings.Fields(r.URL.Query().Get("args")), w))
	})
	go http.Serve(dl, dm)

	b, _ := json.Marshal(map[string]any{"app": "http://" + ln.Addr().String(), "debug": "http://" + dl.Addr().String(),
		"evil": evil.Origin, "victim": victim.Origin})
	fmt.Println(string(b))
	select {}
}
