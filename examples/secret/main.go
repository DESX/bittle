// An example host of the secret module: it logs in with ssh to the target on
// its command line and runs `true`, asking any password and any host key in
// the page it serves. It prints only whether the login worked.
//
//	go run ./examples/secret [-p PORT] [-known-hosts FILE] user@host
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/desx/bittle/secret"
)

const page = `<!doctype html><meta charset="utf-8"><title>ssh asks</title>
<script type="module" src="api/secret/secret.js"></script>
<p>Questions of ssh show here.</p><bittle-secret src="api/secret/"></bittle-secret>`

func main() {
	secret.Main() // first: this binary is also ssh's askpass
	port := flag.Int("p", 22, "ssh port")
	known := flag.String("known-hosts", "known_hosts", "the known-hosts file this example keeps")
	flag.Parse()
	user, host, ok := strings.Cut(flag.Arg(0), "@")
	if flag.NArg() != 1 || !ok || strings.HasPrefix(host, "-") {
		fmt.Fprintln(os.Stderr, "usage: secret [-p PORT] [-known-hosts FILE] user@host")
		os.Exit(2)
	}
	target := secret.Target{User: user, Host: host, Port: *port, Hop: 1, Purpose: "the example's login", KnownHosts: *known}

	s, err := secret.New(secret.Options{})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	// Without guard, a secret path stands in for its token.
	b := make([]byte, 16)
	rand.Read(b)
	root := "/" + hex.EncodeToString(b) + "/"
	mux := http.NewServeMux()
	mux.Handle(root+"api/secret/", http.StripPrefix(root+"api/secret", s.Handler()))
	mux.HandleFunc(root, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		w.Write([]byte(page))
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	go http.Serve(ln, mux)
	fmt.Fprintf(os.Stderr, "open http://%s%s\n", ln.Addr(), root)

	login := func() (bool, string) {
		env, done := s.Env(target)
		args := append(secret.SSHOptions(*known, target), "-p", strconv.Itoa(*port), "--", user+"@"+host, "true")
		cmd := exec.Command("ssh", args...)
		cmd.Env = append(os.Environ(), env...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			done(false)
			return false, err.Error()
		}
		// The token answers only this ssh's askpass (on Linux, only once bound).
		s.Bind(env, cmd.Process.Pid)
		err := cmd.Wait()
		done(err == nil)
		return err == nil, stderr.String()
	}
	worked, stderr := login()
	if _, changed := secret.ChangedKey(stderr); !worked && changed {
		// Once: a reconnect that meets a changed key again stops.
		if ok, _ := s.AskReplaceKey(context.Background(), target, *known); ok {
			worked, _ = login()
		}
	}
	s.Close()
	if !worked {
		fmt.Println("login failed")
		os.Exit(1)
	}
	fmt.Println("login worked")
}
