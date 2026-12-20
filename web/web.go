// Package web serves the engine's HTTP API, its live events and the widgets
// (docs/INTERFACE.md, section 3). The application mounts it and decides who
// may reach it.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle"
)

//go:embed widgets
var files embed.FS

func init() {
	// On Windows these types come from the registry, where they can be wrong.
	mime.AddExtensionType(".js", "text/javascript; charset=utf-8")
	mime.AddExtensionType(".css", "text/css; charset=utf-8")
}

type server struct{ e *bittle.Engine }

// Handler serves one engine. Mount it with http.StripPrefix.
func Handler(e *bittle.Engine) http.Handler {
	s := &server{e}
	widgets, err := fs.Sub(files, "widgets")
	if err != nil {
		panic(err) // the embedded tree always has it
	}
	static := http.StripPrefix("/widgets/", http.FileServer(http.FS(widgets)))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /widgets/", func(w http.ResponseWriter, r *http.Request) {
		// Embedded files have no date: a new binary must not meet an old page.
		w.Header().Set("Cache-Control", "no-store")
		static.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/events", s.events)
	mux.HandleFunc("POST /api/command", s.command)
	mux.HandleFunc("GET /api/info", s.info)
	mux.HandleFunc("GET /api/view/{name}", s.view)
	mux.HandleFunc("GET /api/text", s.text)
	mux.HandleFunc("GET /api/timeline", s.timeline)
	mux.HandleFunc("GET /api/settings", s.settings)
	mux.HandleFunc("GET /api/backends", func(w http.ResponseWriter, _ *http.Request) { reply(w, e.Backends(), nil) })
	mux.HandleFunc("GET /api/kinds", func(w http.ResponseWriter, _ *http.Request) { reply(w, e.Kinds(), nil) })
	mux.HandleFunc("GET /api/asks", func(w http.ResponseWriter, _ *http.Request) { reply(w, e.Asks(), nil) })
	mux.HandleFunc("GET /api/waiting", s.waiting)
	mux.HandleFunc("GET /api/version", s.version)
	return mux
}

func reply(w http.ResponseWriter, v any, err error) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		v = map[string]string{"error": err.Error()}
	}
	json.NewEncoder(w).Encode(v)
}

func number(r *http.Request, name string) int64 {
	n, err := strconv.ParseInt(r.FormValue(name), 10, 64)
	if err != nil {
		f, _ := strconv.ParseFloat(r.FormValue(name), 64)
		return int64(f)
	}
	return n
}

func version(r *http.Request) uint64 { return uint64(max(0, number(r, "v"))) }

func (s *server) info(w http.ResponseWriter, r *http.Request) {
	m, err := s.e.MomentOf(0)
	c := s.e.Config()
	host, _ := os.Hostname()
	reply(w, map[string]any{"app": c.App, "version": c.Version, "engine": bittle.Version, "prefix": c.Prefix,
		"v": m.V, "time": time.Now().UnixMilli(), "file": c.File, "host": host}, err)
}

const maxCommand = 32 << 20

func (s *server) command(w http.ResponseWriter, r *http.Request) {
	// Another site's page can't send this header without asking first.
	if r.Header.Get("X-Bittle") == "" {
		http.Error(w, "the X-Bittle header is missing", http.StatusForbidden)
		return
	}
	var in struct {
		Args []string `json:"args"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCommand)).Decode(&in); err != nil {
		reply(w, nil, err)
		return
	}
	out, code := s.e.Command(r.Context(), in.Args)
	reply(w, map[string]any{"code": code, "out": out}, nil)
}

func (s *server) view(w http.ResponseWriter, r *http.Request) {
	q := bittle.Query{V: version(r), Params: map[string]string{}, Filter: map[string]string{},
		Sort: r.FormValue("sort"), Text: r.FormValue("q"), From: int(number(r, "from")), N: int(number(r, "n"))}
	for k, v := range r.Form {
		if p, ok := strings.CutPrefix(k, "p."); ok && v[0] != "" {
			q.Params[p] = v[0]
		}
		if f, ok := strings.CutPrefix(k, "f."); ok && strings.TrimSpace(v[0]) != "" {
			q.Filter[f] = v[0]
		}
	}
	page, err := s.e.View(r.PathValue("name"), q)
	reply(w, page, err)
}

func (s *server) text(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("part") == "all" {
		parts, err := s.e.TurnTexts(r.FormValue("turn"), int(number(r, "max")), version(r))
		reply(w, parts, err)
		return
	}
	text, err := s.e.TurnText(r.FormValue("turn"), r.FormValue("part"), version(r))
	if err != nil {
		reply(w, nil, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	io.WriteString(w, text)
}

func (s *server) timeline(w http.ResponseWriter, r *http.Request) {
	t, err := s.e.Timeline(r.FormValue("session"), number(r, "from"), number(r, "to"), int(number(r, "px")), version(r))
	reply(w, t, err)
}

func (s *server) settings(w http.ResponseWriter, r *http.Request) {
	scope := r.FormValue("scope")
	fields, values, err := s.e.SettingsAt(scope, version(r))
	reply(w, map[string]any{"scope": scope, "fields": fields, "values": values}, err)
}

func (s *server) waiting(w http.ResponseWriter, r *http.Request) {
	turn, script, ok := s.e.Waiting(r.FormValue("session"))
	reply(w, map[string]any{"waiting": ok, "turn": turn, "script": script}, nil)
}

func (s *server) version(w http.ResponseWriter, r *http.Request) {
	var m bittle.Moment
	var err error
	if r.FormValue("at") != "" {
		m, err = s.e.MomentAt(time.UnixMilli(number(r, "at")))
	} else {
		m, err = s.e.MomentOf(version(r))
	}
	reply(w, map[string]any{"v": m.V, "time": m.Time.UnixMilli(), "latest": m.Latest, "first": m.First.UnixMilli(), "last": m.Last.UnixMilli()}, err)
}

// events is the page's one live connection.
func (s *server) events(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	evs, stop := s.e.Subscribe()
	defer stop()
	send := func(v any) bool {
		b, err := json.Marshal(v)
		if err != nil {
			return false
		}
		if _, err := w.Write([]byte("data: " + string(b) + "\n\n")); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	m, err := s.e.MomentOf(0)
	if err != nil || !send(map[string]any{"type": "hello", "v": m.V, "time": time.Now().UnixMilli()}) {
		return
	}
	for _, q := range s.e.Asks() {
		if !send(map[string]any{"type": "ask", "id": q.ID, "session": q.Session, "text": q.Text, "secret": q.Secret, "canRemember": q.CanRemember, "held": q.Held}) {
			return
		}
	}
	// Appends are read in their own time: at most ten batches a second, and
	// whatever came in between is in the next one.
	batches := make(chan []trak.Append)
	go func() {
		defer close(batches)
		sub := s.e.Appends(m.V)
		for {
			batch, err := sub.Next(ctx)
			if err != nil {
				return
			}
			select {
			case batches <- batch:
			case <-ctx.Done():
				return
			}
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
				return
			}
		}
	}()
	beat := time.NewTicker(15 * time.Second) // shows both sides that the line stands
	defer beat.Stop()
	for {
		ok := true
		select {
		case ev, open := <-evs:
			ok = open && send(ev) // closed: the page fell behind and starts over
		case batch, open := <-batches:
			if !open {
				return
			}
			last := batch[len(batch)-1]
			ok = send(map[string]any{"type": "append", "v": last.Version, "time": last.Time.UnixMilli(), "paths": paths(batch)})
		case <-beat.C:
			ok = send(map[string]any{"type": "beat"})
		case <-ctx.Done():
			return
		}
		if !ok {
			return
		}
	}
}

// paths names what changed, each place once. Past 500 it only names the
// lists at the top, which is enough to know what to look at again.
func paths(batch []trak.Append) []string {
	short := func(p string) string {
		f := strings.SplitN(p, ".", 3)
		return strings.Join(f[:min(len(f), 2)], ".")
	}
	out := []string{}
	seen := map[string]bool{}
	for _, a := range batch {
		p := a.Path
		if len(batch) > 500 {
			p = short(p)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}
