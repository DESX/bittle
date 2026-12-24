// Package cli is the old engine's command line, kept for applications that
// still run the engine. Most commands go to the running engine;
// a few work on their own.
package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/desx/bittle"
	"github.com/desx/bittle/legacy/web"
	"github.com/desx/bittle/rig"
)

// IsCommand reports whether a word begins a command.
func IsCommand(word string) bool {
	switch word {
	case "scenario", "generate", "serve", "--json":
		return true
	}
	for _, c := range bittle.Commands() {
		if c == word {
			return true
		}
	}
	return false
}

// Main runs one command and returns the exit code.
func Main(cfg bittle.Config, args []string, in io.Reader, out, errOut io.Writer) int {
	if err := cfg.Complete(); err != nil {
		fmt.Fprintln(errOut, err)
		return 2
	}
	if len(args) == 0 {
		args = []string{"help"}
	}
	var err error
	switch args[0] {
	case "help":
		err = remote(cfg, args, in, out, errOut)
		if errors.Is(err, errNoEngine) { // help must not need one
			fmt.Fprint(out, bittle.Help(cfg.Prefix, args[1:]))
			err = nil
		}
		if err == nil && len(args) == 1 {
			fmt.Fprintf(out, "Without an engine\n  %[1]s scenario FILE [--file X.trak] [--scale N]\n  %[1]s generate --out X.trak [--sessions N] [--turns M] [--full F] [--seed K]\n  %[1]s serve [--addr A]\n", cfg.Prefix)
		}
	case "version":
		fmt.Fprintf(out, "%s %s (engine %s)\n", cfg.App, cfg.Version, bittle.Version)
	case "scenario":
		err = scenario(cfg, args[1:], out)
	case "generate":
		err = generate(cfg, args[1:], out)
	case "serve":
		err = serve(cfg, args[1:], out)
	default:
		err = remote(cfg, args, in, out, errOut)
	}
	var code exitCode
	if errors.As(err, &code) {
		return int(code)
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}

type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit code %d", int(c)) }

var errNoEngine = errors.New("no engine is running for this file")

// remote sends a command to the engine that has the file open.
func remote(cfg bittle.Config, args []string, in io.Reader, out, errOut io.Writer) error {
	b, err := os.ReadFile(cfg.File + ".addr")
	if err != nil {
		return fmt.Errorf("%w (%s): start it first", errNoEngine, cfg.File)
	}
	var at bittle.Address
	if err := json.Unmarshal(b, &at); err != nil {
		return err
	}
	args = append([]string(nil), args...)
	lines := bufio.NewReader(in)
	for i, a := range args {
		switch {
		case a == "-": // the rest of standard input
			b, err := io.ReadAll(lines)
			if err != nil {
				return err
			}
			args[i] = string(b)
		case args[0] == "backend" && strings.HasSuffix(a, "=-"): // one line: keeps a secret out of the shell's history
			line, err := lines.ReadString('\n')
			if err != nil && err != io.EOF {
				return err
			}
			args[i] = strings.TrimSuffix(a, "-") + strings.TrimRight(line, "\r\n")
		}
	}
	body, err := json.Marshal(map[string]any{"args": args})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, at.URL+"/api/command", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Bittle", "1")
	if at.Token != "" {
		req.Header.Set("Authorization", "Bearer "+at.Token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w (%v): start it first", errNoEngine, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1000))
		return fmt.Errorf("the engine answered %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	var r struct {
		Code int
		Out  string
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return err
	}
	if r.Code != 0 {
		io.WriteString(errOut, r.Out)
		return exitCode(r.Code)
	}
	_, err = io.WriteString(out, r.Out)
	return err
}

// split lets flags come before or after the one plain argument.
func split(fs *flag.FlagSet, args []string) (plain []string, err error) {
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return plain, nil
		}
		plain = append(plain, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func scenario(cfg bittle.Config, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("scenario", flag.ContinueOnError)
	fs.SetOutput(out)
	file := fs.String("file", "", "the trak file to use (default: a new one in a temporary folder)")
	scale := fs.Float64("scale", 1, "run every engine timer this many times faster")
	plain, err := split(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(plain) != 1 {
		return errors.New("usage: scenario FILE [--file X.trak] [--scale N]\n\n" + rig.ScenarioHelp)
	}
	text, err := os.ReadFile(plain[0])
	if err != nil {
		return err
	}
	cfg.TimeScale = *scale
	if cfg.File = *file; cfg.File == "" {
		dir, err := os.MkdirTemp("", cfg.Prefix+"-scenario-")
		if err != nil {
			return err
		}
		cfg.File = filepath.Join(dir, "scenario.trak")
		// Scripts run in a folder of their own, not in somebody's home.
		work := filepath.Join(dir, "work")
		if err := os.Mkdir(work, 0o700); err != nil {
			return err
		}
		given := cfg.Defaults
		cfg.Defaults = map[string]string{"workdir": filepath.ToSlash(work)}
		for k, v := range given {
			cfg.Defaults[k] = v
		}
		fmt.Fprintln(out, "file:", cfg.File)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return rig.Run(ctx, cfg, string(text), out)
}

func generate(cfg bittle.Config, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	fs.SetOutput(out)
	o := rig.GenerateOptions{App: cfg.App, Folder: cfg.Folder, Prefix: cfg.Prefix}
	fs.StringVar(&o.Out, "out", "", "the file to write; it must not exist")
	fs.IntVar(&o.Sessions, "sessions", 100, "how many sessions")
	fs.IntVar(&o.Turns, "turns", 100, "turns in each session")
	fs.Float64Var(&o.Full, "full", 1, "the share of turns with everything a real one has; the rest have a prompt only, which is faster")
	fs.Uint64Var(&o.Seed, "seed", 1, "the same seed writes the same content")
	plain, err := split(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if o.Out == "" || len(plain) > 0 {
		return errors.New("usage: generate --out X.trak [--sessions N] [--turns M] [--full F] [--seed K]")
	}
	return rig.Generate(o, out)
}

// serve runs an engine with the bare test page.
func serve(cfg bittle.Config, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(out)
	addr := fs.String("addr", "127.0.0.1:7718", "the address to listen on; only this machine")
	file := fs.String("file", cfg.File, "the trak file")
	scale := fs.Float64("scale", 1, "run every engine timer this many times faster")
	if _, err := split(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("serve has no access control, so it listens on this machine only")
	}
	cfg.File, cfg.TimeScale = *file, *scale
	cfg.Logf = func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }
	e, err := bittle.Open(cfg)
	if err != nil {
		return err
	}
	defer e.Close()
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	url := "http://" + ln.Addr().String()
	if err := e.SetAddr(url, ""); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s/widgets/test.html\n", url)
	api := web.Handler(e)
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A foreign name pointed at this address must not get in.
		h, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			h = r.Host
		}
		if ip := net.ParseIP(strings.Trim(h, "[]")); h != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		api.ServeHTTP(w, r)
	})}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
