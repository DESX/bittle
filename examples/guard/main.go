// Command guard serves a hello page behind guard and prints the login link.
package main

import (
	"fmt"
	"log"
	"net"
	"net/http"

	"github.com/desx/bittle/guard"
)

func main() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	g, err := guard.New(guard.Options{Addr: ln.Addr().String()})
	if err != nil {
		log.Fatal(err)
	}
	hello := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "hello") })
	fmt.Println("open", g.URL())
	log.Fatal(http.Serve(ln, g.Wrap(hello)))
}
