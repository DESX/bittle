package main

import (
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/desx/bittle/approve"
	"github.com/desx/bittle/connections"
	"github.com/desx/bittle/guard"
	"github.com/desx/bittle/history"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/secret"
	"github.com/desx/bittle/settings"
	"github.com/desx/bittle/shell"
	"github.com/desx/bittle/web"
	"github.com/desx/bittle/widgets"
	trak "github.com/desx/trak/go"
)

//go:embed page
var pageFiles embed.FS

// serve runs the application: the host with messaging, history, settings,
// connections and approve, secret for ssh's questions, and the page and its
// API behind guard.
func serve(args []string) int {
	fl := flag.NewFlagSet("serve", flag.ContinueOnError)
	data := fl.String("data", defaultData(), "the record; the token file is next to it, as FILE.token")
	addr := fl.String("addr", "127.0.0.1:7717", "where to listen, as the browser reaches it; port 0 picks a free one")
	token := fl.String("token", "", "the page's token, at least 22 letters and digits; empty: the token file's, or a new one")
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if fl.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "bittle serve: unexpected %q\n", fl.Arg(0))
		return 2
	}
	if err := open(*data, *addr, *token); err != nil {
		fmt.Fprintln(os.Stderr, "bittle serve:", err)
		return 1
	}
	return 0
}

// open opens everything and serves until a signal.
func open(data, addr, token string) error {
	data, err := filepath.Abs(data)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(data), 0o700); err != nil {
		return err
	}
	sec, err := secret.New(secret.Options{Logf: log.Printf})
	if err != nil {
		return err
	}
	defer sec.Close()
	conns := connections.New(connections.Options{})
	var set *settings.Settings
	opened := make(chan struct{}) // set is known; the gate may be asked while the host opens
	gate := approve.New(approve.Options{On: func(s *host.Session) bool {
		<-opened
		return set == nil || set.Values(s.Number()).Bool("approve")
	}})

	defs := settings.BuiltIn()
	defs[0].Default = "main" // model: the connection a new session uses, unless the form says another
	defs = append(defs, settings.Setting{Name: "approve", Label: "Approve each job", Kind: settings.Bool, Default: "false",
		Help: "Each program the agent starts waits for your approval"})
	var h *host.Host
	set, h, err = settings.Open(settings.Options{Settings: defs, Model: conns.Model, Runner: runner(sec, filepath.Join(filepath.Dir(data), "known_hosts"))},
		host.Options{File: data, Gate: gate.Gate, Logf: log.Printf, Modules: []host.Module{
			web.Module(), messaging.Module(), conns.Module(), gate.Module(),
			history.Module(history.Options{File: func() *trak.File { return h.File().File }}),
		}})
	close(opened)
	if err != nil {
		return fmt.Errorf("cannot open %s (is bittle serve already running?): %w", data, err)
	}
	defer h.Close()
	if err := conns.Load(h.File()); err != nil {
		return err
	}
	w := web.New(h, web.Options{Open: func(s *host.Session, file string) (*os.File, error) {
		if len(set.Values(s.Number()).Hops("run_context")) > 0 {
			return nil, errors.New("this session's output is at the far end of its run context")
		}
		return os.Open(file)
	}})
	defer w.Close()

	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	g, err := guard.New(guard.Options{Addr: l.Addr().String(), Token: token, File: data + ".token"})
	if err != nil {
		l.Close()
		return err
	}
	page, _ := fs.Sub(pageFiles, "page")
	mux := http.NewServeMux()
	mux.Handle("/api/", http.StripPrefix("/api", w))
	mux.Handle("/api/history", history.Handler(h.File().File))
	mux.Handle("/api/settings/", http.StripPrefix("/api/settings", set.Handler()))
	mux.Handle("/api/connections", http.StripPrefix("/api", conns.Handler()))
	mux.Handle("/api/connections/", http.StripPrefix("/api", conns.Handler()))
	mux.Handle("/api/approve/", http.StripPrefix("/api/approve/", gate.Handler(h)))
	mux.Handle("/api/secret/", http.StripPrefix("/api/secret", sec.Handler()))
	mux.Handle("/widgets/", http.StripPrefix("/widgets", widgets.Handler(web.Widgets, settings.Widgets, connections.Widgets, approve.Widgets)))
	mux.Handle("/", http.FileServerFS(page))

	// Event streams never end by themselves: no write timeout, and a stop
	// closes the connections instead of waiting for them.
	srv := &http.Server{Handler: g.Wrap(mux), ReadHeaderTimeout: 10 * time.Second}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go func() {
		log.Printf("stopping on %v", <-sigs)
		srv.Close()
	}()
	fmt.Printf("bittle serve: open this link in a browser; it works once (bittle link makes another)\n\n  %s\n\nData: %s\n", g.URL(), data)
	if !l.Addr().(*net.TCPAddr).IP.IsLoopback() {
		fmt.Println("Listening beyond this machine, without encryption: anyone who can read the traffic can run commands here.")
	}
	if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// runner is shell's runner, whose ssh hops ask the person through secret,
// with host keys kept in known.
func runner(sec *secret.Server, known string) func(settings.RunContext) func(host.RunnerConfig) (host.Runner, error) {
	return func(c settings.RunContext) func(host.RunnerConfig) (host.Runner, error) {
		local := shell.LocalSSH(c.Hops)
		target := func(hop int) secret.Target {
			user, name, ok := strings.Cut(c.Hops[hop-1].Target, "@")
			if !ok {
				user, name = "", user
			}
			port, err := strconv.Atoi(c.Hops[hop-1].Port)
			if err != nil {
				port = 22
			}
			return secret.Target{User: user, Host: name, Port: port, Hop: hop, Hops: local,
				Purpose: fmt.Sprintf("run context of session %d", c.Session)}
		}
		return shell.Runner(shell.Options{Hops: c.Hops, Workdir: c.Workdir, Programs: c.Programs,
			Folder: fmt.Sprintf(".bittle/s%d", c.Session),
			// The token is void after its secret, or unused after secret's
			// TokenLife; the runner does not say when a login is done.
			SSHEnv:     func(hop, _ int) []string { env, _ := sec.Env(target(hop)); return env },
			SSHOptions: func(hop int) []string { return secret.SSHOptions(known, target(hop)) },
		})
	}
}
