package tunnel

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Widgets holds tunnels.js and tunnels.css, for widgets.Handler, beside
// web's client.js and frame's frame.js.
//
//go:embed tunnels.js tunnels.css
var Widgets embed.FS

// Handler is the person's door: list, open, approve, close, and a login link
// for each tunnel. The application mounts it behind its guard, with the
// prefix stripped; it checks nobody itself.
func (ts *Tunnels) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /list", func(w http.ResponseWriter, r *http.Request) {
		reply(w, ts.List(), nil)
	})
	mux.HandleFunc("POST /open", func(w http.ResponseWriter, r *http.Request) {
		var a struct{ Target, Remote, Name string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&a); err != nil {
			reply(w, nil, err)
			return
		}
		t, err := ts.Open(a.Target, a.Remote, a.Name, false)
		reply(w, t, err)
	})
	// Each carries the tunnel's id and the target and remote the person saw,
	// and is refused if the tunnel is no longer that one.
	shown := func(path string, f func(r Ref) (any, error)) {
		mux.HandleFunc("POST /"+path, func(w http.ResponseWriter, r *http.Request) {
			var a Ref
			if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&a); err != nil {
				reply(w, nil, err)
				return
			}
			v, err := f(a)
			reply(w, v, err)
		})
	}
	shown("approve", func(r Ref) (any, error) { return nil, ts.Approve(r) })
	shown("close", func(r Ref) (any, error) { return nil, ts.Close(r) })
	shown("login", func(r Ref) (any, error) {
		u, err := ts.Login(r)
		return map[string]string{"url": u}, err
	})
	return mux
}

func reply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		v = map[string]string{"error": err.Error()}
	}
	json.NewEncoder(w).Encode(v)
}

// Usage is the agent's help for its commands.
const Usage = `usage: tunnel open TARGET [HOST:]PORT [--name NAME] | list | check NAME | close NAME`

// Prompt tells the model about the commands. {P} is the prefix, as the host
// fills it in.
const Prompt = "`{P} tunnel open TARGET [HOST:]PORT [--name NAME]` opens an SSH tunnel to a web UI at the far end, " +
	"for the person to see in the application; `{P} tunnel list|check NAME|close NAME`. " +
	"A target the person has not allowed waits for their yes."

// Command is the agent's door: it never prints a token or a login link,
// can't approve its own tunnel, and lists, checks and closes only tunnels the
// agent opened; the person's stay unseen. The host passes the arguments after
// the word "tunnel".
func (ts *Tunnels) Command(args []string, out io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(out, Usage)
		return 2
	}
	switch {
	case args[0] == "open" && (len(args) == 3 || len(args) == 5 && args[3] == "--name"):
		name := ""
		if len(args) == 5 {
			name = args[4]
		}
		t, err := ts.Open(args[1], args[2], name, true)
		if err != nil {
			fmt.Fprintln(out, err)
			return 1
		}
		for end := time.Now().Add(15 * time.Second); t.State == "starting" && time.Now().Before(end); {
			time.Sleep(100 * time.Millisecond)
			t = ts.again(t)
		}
		fmt.Fprintln(out, describe(t))
		return map[bool]int{true: 0, false: 1}[t.State == "up" || t.State == "pending"]
	case args[0] == "list" && len(args) == 1:
		for _, t := range ts.List() {
			if t.ByAgent {
				fmt.Fprintln(out, describe(t))
			}
		}
		return 0
	case args[0] == "check" && len(args) == 2:
		s, err := ts.check(args[1], true)
		if err != nil {
			fmt.Fprintln(out, err)
			return 1
		}
		fmt.Fprintln(out, s)
		return 0
	case args[0] == "close" && len(args) == 2:
		if err := ts.closeByAgent(args[1]); err != nil {
			fmt.Fprintln(out, err)
			return 1
		}
		return 0
	}
	fmt.Fprintln(out, Usage)
	return 2
}

func (ts *Tunnels) get(name string) Tunnel {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if t := ts.all[name]; t != nil {
		return t.view()
	}
	return Tunnel{Name: name, State: "closed"}
}

// again is tunnel v as it is now, found by its id, or closed: the agent's
// open waits on its own tunnel, not on one of the same name opened since.
func (ts *Tunnels) again(v Tunnel) Tunnel {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if t := ts.all[v.Name]; t != nil && t.ID == v.ID {
		return t.view()
	}
	v.State, v.Error = "closed", ""
	return v
}

func describe(t Tunnel) string {
	s := fmt.Sprintf("%s %s %s %s", t.Name, t.State, t.Target, t.Remote)
	if t.State == "pending" {
		s += " (waiting for the person to allow it)"
	}
	if t.Error != "" {
		s += ": " + t.Error
	}
	return s
}
