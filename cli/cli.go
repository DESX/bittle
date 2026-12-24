// Package cli is the bittle command line as a client of a running web: it
// lists, starts, sends to, shows, follows and stops sessions, and asks guard
// for a login link. It finds the server's address and token in the token
// file guard writes, which must be this user's own private file, and sends
// the token as a bearer token. docs/ARCHITECTURE.md, section 4, is its
// contract.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/desx/bittle/guard"
)

// Options are what the application tells the command line.
type Options struct {
	File   string       // the token file, guard.Options.File of the server
	Base   string       // where web is mounted, with history at Base+"history"; "": /api/
	Name   string       // the command's name, for usage; "": bittle
	Client *http.Client // nil: one that uses no proxy
}

// Usage lists the commands; %[1]s is the command's name.
const Usage = `usage:
  %[1]s list [--all]                    the sessions: number, state, name, folder
  %[1]s start NAME [TEXT]               a new session, with TEXT as its first message; prints its number
  %[1]s send N TEXT                     a message to session N
  %[1]s show N [--kind KIND] [--last K] [--grep TEXT] [--full]
                                        its history, one line per item (KIND: user, agent,
                                        scripts, outputs, watchdog, compactions, all; default all)
  %[1]s follow N                        the messages of session N as they come, until interrupted
  %[1]s stop N                          stop what session N does
  %[1]s link                            a new one-time login link for a browser
TEXT - reads standard input.`

// Commands are the words Run takes.
var Commands = []string{"list", "start", "send", "show", "follow", "stop", "link"}

// errUsage is a mistake in the command line: exit code 2.
type errUsage string

func (e errUsage) Error() string { return string(e) }

// Run runs one command and returns its exit code: 0 done, 1 not found or
// refused, 2 a usage mistake. follow runs until ctx ends.
func Run(ctx context.Context, o Options, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if o.Name == "" {
		o.Name = "bittle"
	}
	err := run(ctx, o, args, stdin, stdout)
	var usage errUsage
	switch {
	case errors.As(err, &usage):
		fmt.Fprintf(stderr, "%s: %v\n"+Usage+"\n", o.Name, err, o.Name)
		return 2
	case errors.Is(err, errNothing):
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "%s: %v\n", o.Name, err)
		return 1
	}
	return 0
}

var errNothing = errors.New("nothing found")

func run(ctx context.Context, o Options, args []string, stdin io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errUsage("which command?")
	}
	cmd, args := args[0], args[1:]
	counts, known := map[string][2]int{"list": {0, 0}, "start": {1, -1}, "send": {2, -1}, "show": {1, 1},
		"follow": {1, 1}, "stop": {1, 1}, "link": {0, 0}}[cmd]
	if !known {
		return errUsage(fmt.Sprintf("unknown command %q", cmd))
	}
	plain, flags, err := split(args, map[string]bool{"--all": true, "--full": true})
	if err != nil {
		return err
	}
	allowed := strings.Fields(map[string]string{"list": "--all", "show": "--kind --last --grep --full"}[cmd])
	for f := range flags {
		if !slices.Contains(allowed, f) {
			return errUsage(fmt.Sprintf("%s: unknown flag %s", cmd, f))
		}
	}
	if len(plain) < counts[0] || counts[1] >= 0 && len(plain) > counts[1] {
		return errUsage(fmt.Sprintf("%s: wrong number of arguments", cmd))
	}
	n := 0
	if counts[0] > 0 && cmd != "start" {
		if n, err = strconv.Atoi(plain[0]); err != nil || n < 1 {
			return errUsage(fmt.Sprintf("%q is not a session number", plain[0]))
		}
	}
	c, err := connect(o)
	if err != nil {
		return err
	}
	switch cmd {
	case "list":
		return c.list(ctx, out, flags["--all"] != "")
	case "start":
		var b struct{ N int }
		text, err := message(plain[1:], stdin, false)
		if err == nil {
			err = c.call(ctx, "POST", "sessions", map[string]string{"name": plain[0], "text": text}, &b)
		}
		if err == nil {
			fmt.Fprintln(out, b.N)
		}
		return err
	case "send":
		text, err := message(plain[1:], stdin, true)
		if err != nil {
			return err
		}
		return c.call(ctx, "POST", fmt.Sprintf("sessions/%d/send", n), map[string]string{"text": text}, nil)
	case "stop":
		return c.call(ctx, "POST", fmt.Sprintf("sessions/%d/stop", n), map[string]string{}, nil)
	case "show":
		return c.show(ctx, out, n, flags)
	case "follow":
		return c.follow(ctx, out, n)
	case "link":
		var link bytes.Buffer
		if err := c.do(ctx, "POST", c.root+guard.LinkPath, nil, &link); err != nil {
			return err
		}
		_, err := out.Write(link.Bytes())
		return err
	}
	return nil
}

// split takes the flags from anywhere among the arguments; a flag not in
// bare takes the next argument, or one after "=".
func split(args []string, bare map[string]bool) (plain []string, flags map[string]string, err error) {
	flags = map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "--") {
			plain = append(plain, a)
			continue
		}
		name, value, given := strings.Cut(a, "=")
		switch {
		case !given && bare[name]:
			value = "1"
		case !given && i+1 < len(args):
			i++
			value = args[i]
		case !given || bare[name]:
			return nil, nil, errUsage(fmt.Sprintf("%s: wrong use", name))
		}
		flags[name] = value
	}
	return plain, flags, nil
}

// message joins the words of a message; "-" alone is standard input, less
// its last newline.
func message(words []string, stdin io.Reader, need bool) (string, error) {
	text := strings.Join(words, " ")
	if text == "-" {
		b, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
		if err != nil {
			return "", err
		}
		text = strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	}
	if need && strings.TrimSpace(text) == "" {
		return "", errUsage("the message is empty")
	}
	return text, nil
}

// client is a server found through the token file.
type client struct {
	root, base, token string
	http              *http.Client
}

func connect(o Options) (*client, error) {
	addr, token, err := guard.ReadTokenFile(o.File)
	if err != nil {
		return nil, fmt.Errorf("no server to talk to: %v (is %s serve running?)", err, o.Name)
	}
	if o.Base == "" {
		o.Base = "/api/"
	}
	if o.Client == nil {
		// No proxy: the token goes nowhere but the server.
		o.Client = &http.Client{Transport: &http.Transport{Proxy: nil}}
	}
	root := "http://" + addr
	return &client{root: root, base: root + "/" + strings.Trim(o.Base, "/") + "/", token: token, http: o.Client}, nil
}

// call sends body as JSON to path under the base and reads the answer into v.
func (c *client) call(ctx context.Context, method, path string, body, v any) error {
	var b bytes.Buffer
	if err := c.do(ctx, method, c.base+path, body, &b); err != nil {
		return err
	}
	if v == nil {
		return nil
	}
	return json.Unmarshal(b.Bytes(), v)
}

// do sends a request with the token and copies a good answer to out; a
// refusal is an error with the server's own words.
func (c *client) do(ctx context.Context, method, u string, body any, out io.Writer) error {
	var in io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		in = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, in)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-Bittle", "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("the server at %s: %v", c.root, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var e struct{ Error string }
		if json.Unmarshal(b, &e) != nil || e.Error == "" {
			e.Error = strings.TrimSpace(string(b))
		}
		return fmt.Errorf("%s (%d)", e.Error, resp.StatusCode)
	}
	_, err = io.Copy(out, resp.Body)
	return err
}

// list prints every session, page by page, in columns.
func (c *client) list(ctx context.Context, out io.Writer, all bool) error {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for offset := 0; ; {
		var p struct {
			Total int
			Rows  []struct {
				Cells struct {
					N                   int
					Name, State, Folder string
				}
			}
		}
		q := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {"500"}}
		if all {
			q.Set("hidden", "1")
		}
		if err := c.call(ctx, "GET", "sessions?"+q.Encode(), nil, &p); err != nil {
			return err
		}
		for _, r := range p.Rows {
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\n", r.Cells.N, r.Cells.State, r.Cells.Name, r.Cells.Folder)
		}
		offset += len(p.Rows)
		if len(p.Rows) == 0 || offset >= p.Total {
			return tw.Flush()
		}
	}
}

// show prints history's lines; none found is exit code 1, as grep's.
func (c *client) show(ctx context.Context, out io.Writer, n int, flags map[string]string) error {
	q := url.Values{"session": {strconv.Itoa(n)}, "text": {"all"}}
	for name, v := range flags {
		q.Set(map[string]string{"--kind": "text", "--last": "last", "--grep": "grep", "--full": "full"}[name], v)
	}
	counted := &counter{w: out}
	if err := c.do(ctx, "GET", c.base+"history?"+q.Encode(), nil, counted); err != nil {
		return err
	}
	if counted.n == 0 {
		return errNothing
	}
	return nil
}

type counter struct {
	w io.Writer
	n int
}

func (c *counter) Write(p []byte) (int, error) { c.n += len(p); return c.w.Write(p) }

// follow prints the person's and the agent's messages as they come, in
// history's form, until ctx ends.
func (c *client) follow(ctx context.Context, out io.Writer, n int) error {
	type page struct {
		Version uint64
		Rows    []struct {
			Cells struct {
				Turn               int
				Time               int64
				Kind, Text, Source string
				Version            uint64
			}
		}
	}
	read := func(q string) (p page, err error) {
		err = c.call(ctx, "GET", fmt.Sprintf("history?session=%d&lists=inbox,agent&%s", n, q), nil, &p)
		return p, err
	}
	p, err := read("offset=-1&limit=1")
	for v := p.Version; err == nil; {
		if p, err = read(fmt.Sprintf("after=%d&wait=50&limit=1000", v)); err != nil {
			break
		}
		for _, r := range p.Rows {
			x := r.Cells
			if x.Kind == "post" {
				x.Text = x.Source + ": " + x.Text
			}
			at := time.UnixMilli(x.Time).UTC().Format("2006-01-02T15:04:05Z")
			if _, err := fmt.Fprintf(out, "%d %s %s %s\n", x.Turn, at, x.Kind, oneLine(x.Text)); err != nil {
				return err
			}
			v = x.Version
		}
	}
	if ctx.Err() != nil {
		return nil // interrupted: the way follow ends
	}
	return err
}

// oneLine is history's: newlines as ⏎, cut after 1000 bytes.
func oneLine(text string) string {
	text = strings.NewReplacer("\r\n", "⏎", "\n", "⏎", "\r", "⏎").Replace(strings.TrimRight(text, "\r\n"))
	if len(text) <= 1000 {
		return text
	}
	cut := 1000
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return fmt.Sprintf("%s… (%d bytes more: show --full shows all)", text[:cut], len(text)-cut)
}
