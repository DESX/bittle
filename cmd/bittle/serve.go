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
	"github.com/desx/bittle/frame"
	"github.com/desx/bittle/guard"
	"github.com/desx/bittle/history"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/secret"
	"github.com/desx/bittle/settings"
	"github.com/desx/bittle/shell"
	"github.com/desx/bittle/tunnel"
	"github.com/desx/bittle/web"
	"github.com/desx/bittle/widgets"
	trak "github.com/desx/trak/go"
)

//go:embed page
var pageFiles embed.FS

// serve runs the application: the host with messaging, history, settings,
// connections, approve and tunnel, secret for ssh's questions, and the page
// and its API behind guard.
func serve(args []string) int {
	fl := flag.NewFlagSet("serve", flag.ContinueOnError)
	data := fl.String("data", defaultData(), "the record; the token file is next to it, as FILE.token")
	addr := fl.String("addr", "127.0.0.1:7717", "where to listen, as the browser reaches it; port 0 picks a free one")
	if err := fl.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if fl.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "bittle serve: unexpected %q\n", fl.Arg(0))
		return 2
	}
	if err := open(*data, *addr, ""); err != nil {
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
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer l.Close()
	sec, err := secret.New(secret.Options{Logf: log.Printf})
	if err != nil {
		return err
	}
	defer sec.Close()
	known := filepath.Join(filepath.Dir(data), "known_hosts")
	ts, err := tunnels(sec, known, l.Addr().(*net.TCPAddr))
	if err != nil {
		return err
	}
	defer ts.CloseAll()
	conns := connections.New(connections.Options{})
	var set *settings.Settings
	opened := make(chan struct{}) // set is known; the gate may be asked while the host opens
	gate := approve.New(approve.Options{On: func(s *host.Session) bool {
		<-opened
		return set == nil || set.Values(s.Number()).Bool("approve")
	}, Bash: func(s *host.Session) string {
		<-opened
		if set == nil {
			return ""
		}
		return checkBash(set.Values(s.Number()))
	}})

	defs := settings.BuiltIn()
	defs[0].Default = "main" // model: the connection a new session uses, unless the form says another
	defs = append(defs, settings.Setting{Name: "approve", Label: "Approve each job", Kind: settings.Bool, Default: "false",
		Help: "Each program the agent starts waits for your approval"})
	var h *host.Host
	set, h, err = settings.Open(settings.Options{Settings: defs, Model: conns.Model, Runner: runner(sec, known)},
		host.Options{File: data, Gate: gate.Gate, Logf: log.Printf, Modules: []host.Module{
			web.Module(), messaging.Module(), conns.Module(), gate.Module(), tunnel.Module(ts),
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

	g, err := guard.New(guard.Options{Addr: l.Addr().String(), Token: token, File: data + ".token", Frames: ts.Origins})
	if err != nil {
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
	mux.Handle("/api/tunnel/", http.StripPrefix("/api/tunnel", ts.Handler()))
	mux.Handle("/widgets/", http.StripPrefix("/widgets", widgets.Handler(web.Widgets, settings.Widgets, connections.Widgets,
		approve.Widgets, frame.Widgets, tunnel.Widgets)))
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

// tunnels are the person's and the agent's SSH tunnels, whose logins ask the
// person through secret, with host keys kept in known. Only the page, at
// addr, may frame one.
func tunnels(sec *secret.Server, known string, addr *net.TCPAddr) (*tunnel.Tunnels, error) {
	target := func(t string) secret.Target {
		user, name, ok := strings.Cut(t, "@")
		if !ok {
			user, name = "", user
		}
		return secret.Target{User: user, Host: name, Port: 22, Hop: 1, Purpose: "a tunnel"}
	}
	ancestors := []string{"http://" + addr.String()}
	if addr.IP.IsLoopback() { // guard takes every loopback name with the port
		ancestors = append(ancestors, fmt.Sprintf("http://localhost:%d", addr.Port))
	}
	return tunnel.New(tunnel.Options{KnownHosts: known, Logf: log.Printf, Ancestors: ancestors,
		// A token is void after its secret, or unused after secret's TokenLife.
		Askpass: func(t string) []string { env, _ := sec.Env(target(t)); return env },
		Started: bind(sec),
		SSHFor:  func(t string) []string { return secret.SSHOptions(known, target(t)) },
	})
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
			SSHStarted: bind(sec),
		})
	}
}

// checkBash is the bash that checks a session's edit: the one its runner
// uses (shell.LocalBash), or "" for a run context with hops, whose bash is
// at the far end: then an edit is not checked.
func checkBash(v settings.Values) string {
	if len(v.Hops("run_context")) > 0 {
		return ""
	}
	return shell.LocalBash(shell.Programs{Bash: v["bash"]})
}

// bind ties the askpass tokens an ssh was started with to that process, so
// a program that read them from /proc can't ask with them (secret's Bind).
func bind(sec *secret.Server) func(pid int, env []string) func(bool) {
	return func(pid int, env []string) func(bool) {
		done, err := sec.Bind(env, pid)
		if err != nil {
			log.Printf("secret: %v", err)
		}
		return done
	}
}
