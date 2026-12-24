// Package web is the HTTP face of a host: the sessions as table pages, the
// person's actions on them, the event stream and a program's output, with
// client.js and the status widget. It decides nothing about who may reach
// it: the application mounts it behind guard. docs/ARCHITECTURE.md, section
// 4, is its contract.
package web

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

// Widgets holds client.js and status.js, for the application to serve beside
// bittle.css and the other widgets.
//
//go:embed client.js status.js
var Widgets embed.FS

// Module gives the record web's own lists. Pass it in host.Options.Modules.
func Module() host.Module {
	return host.Module{Name: "web", Session: `  web_name: list(str) = "",       # web: the name the person gave it, over the first one
  web_folder: list(str) = "",     # web: its folder in the sessions list; "" for none
  web_hidden: list(bool) = false, # web: left out of the sessions list unless asked for
`}
}

// Options are what web needs from the application. The Spec of a new
// session comes from host.Options.Spec.
type Options struct {
	// Open opens a program's output file, as its runner named it, for the
	// output endpoint. nil: a careful os.Open, right for programs that run
	// on this machine: only a regular file of this user's, not through a
	// link at its last step, without waiting (see openOutput). An application
	// with remote run contexts sets its own, or one that refuses; web takes
	// only a regular file from either.
	Open func(s *host.Session, file string) (*os.File, error)
	Beat time.Duration // the event stream's heartbeat; 0: 15 s
}

// Web serves one host. It is an http.Handler; mount it with http.StripPrefix.
type Web struct {
	h   *host.Host
	o   Options
	mux *http.ServeMux
	hub hub

	mu    sync.Mutex    // guards meta
	meta  map[int]*meta // by session number, read from the record when first needed
	locks sync.Map      // session number to *sync.Mutex: one session's appends in order
}

// meta is what the sessions list shows of a session besides its state.
type meta struct {
	name, folder string
	hidden       bool
	since        int64 // ms since 1970: when the state last changed
	running      []int // its jobs that run, the latest last: not its watchdog or monitor programs
}

// New serves h. Close ends what it started.
func New(h *host.Host, o Options) *Web {
	if o.Open == nil {
		o.Open = openOutput
	}
	if o.Beat <= 0 {
		o.Beat = 15 * time.Second
	}
	w := &Web{h: h, o: o, mux: http.NewServeMux(), meta: map[int]*meta{}}
	w.hub.start(w)
	m := w.mux
	m.HandleFunc("GET /sessions", w.list)
	m.HandleFunc("POST /sessions", w.post(w.start))
	m.HandleFunc("GET /sessions/{n}", w.one(func(s *host.Session, _ *http.Request) (any, error) { return w.status(s), nil }))
	m.HandleFunc("POST /sessions/{n}/send", w.post(w.one(w.send)))
	m.HandleFunc("POST /sessions/{n}/stop", w.post(w.one(func(s *host.Session, _ *http.Request) (any, error) { s.Stop(); return w.status(s), nil })))
	m.HandleFunc("POST /sessions/{n}/rename", w.post(w.one(w.set("web_name"))))
	m.HandleFunc("POST /sessions/{n}/move", w.post(w.one(w.set("web_folder"))))
	m.HandleFunc("POST /sessions/{n}/hide", w.post(w.one(w.set("web_hidden"))))
	m.HandleFunc("GET /sessions/{n}/programs/{p}/output", w.output)
	m.HandleFunc("GET /events", w.events)
	return w
}

func (w *Web) ServeHTTP(rw http.ResponseWriter, r *http.Request) { w.mux.ServeHTTP(rw, r) }

// Close ends the event streams and the subscription to the host.
func (w *Web) Close() { w.hub.close() }

// answer writes v as JSON, or err as {"error": ...} with code.
func answer(rw http.ResponseWriter, code int, v any, err error) {
	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Cache-Control", "no-store")
	if err != nil {
		v = map[string]string{"error": err.Error()}
	}
	rw.WriteHeader(code)
	json.NewEncoder(rw).Encode(v)
}

// post refuses a request without X-Bittle: 1, a header a form can't send.
func (w *Web) post(next http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Bittle") != "1" {
			answer(rw, http.StatusForbidden, nil, errors.New("a POST needs the header X-Bittle: 1"))
			return
		}
		r.Body = http.MaxBytesReader(rw, r.Body, 1<<20)
		next(rw, r)
	}
}

// one finds the session of the path's {n} and answers what f gives.
func (w *Web) one(f func(s *host.Session, r *http.Request) (any, error)) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.PathValue("n"))
		s := w.h.Session(n)
		if s == nil {
			answer(rw, http.StatusNotFound, nil, fmt.Errorf("no session %q", r.PathValue("n")))
			return
		}
		v, err := f(s, r)
		code := http.StatusOK
		if err != nil {
			code = http.StatusBadRequest
		}
		answer(rw, code, v, err)
	}
}

// body reads a POST's JSON object.
type body struct {
	Name, Folder, Text string
	Hidden             bool
}

func read(r *http.Request) (b body, err error) {
	if err = json.NewDecoder(r.Body).Decode(&b); err != nil {
		return b, fmt.Errorf("the body must be a JSON object: %w", err)
	}
	for _, s := range []string{b.Name, b.Folder} {
		if len(s) > 200 || strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return b, errors.New("a name or folder is one line of at most 200 bytes")
		}
	}
	b.Name, b.Folder = strings.TrimSpace(b.Name), strings.Trim(strings.TrimSpace(b.Folder), "/")
	return b, nil
}

// start makes a session: {name, folder?, text?}; text is its first message.
func (w *Web) start(rw http.ResponseWriter, r *http.Request) {
	b, err := read(r)
	if err != nil {
		answer(rw, http.StatusBadRequest, nil, err)
		return
	}
	s, err := w.h.Start(b.Name)
	if err == nil && b.Folder != "" {
		err = w.write(s, "web_folder", b.Folder)
	}
	if errors.Is(err, host.ErrSpec) {
		answer(rw, http.StatusBadRequest, nil, err)
		return
	}
	if err != nil {
		answer(rw, http.StatusInternalServerError, nil, err)
		return
	}
	if b.Text != "" {
		s.Send("user", b.Text)
	}
	answer(rw, http.StatusCreated, w.status(s), nil)
}

// send gives the session a message from the person: {text}.
func (w *Web) send(s *host.Session, r *http.Request) (any, error) {
	b, err := read(r)
	switch {
	case err != nil:
		return nil, err
	case strings.TrimSpace(b.Text) == "":
		return nil, errors.New("the message is empty")
	case s.State() == "broken":
		return nil, fmt.Errorf("the session is stopped: %v", s.Err())
	}
	s.Send("user", b.Text)
	return w.status(s), nil
}

// set records one of web's own lists: rename {name}, move {folder}, hide {hidden}.
func (w *Web) set(list string) func(s *host.Session, r *http.Request) (any, error) {
	return func(s *host.Session, r *http.Request) (any, error) {
		b, err := read(r)
		if err != nil {
			return nil, err
		}
		v := map[string]any{"web_name": b.Name, "web_folder": b.Folder, "web_hidden": b.Hidden}[list]
		if list == "web_name" && b.Name == "" {
			return nil, errors.New("the name is empty")
		}
		if err := w.write(s, list, v); err != nil {
			return nil, err
		}
		return w.status(s), nil
	}
}

// write appends to one of web's lists and keeps meta in step. The append
// waits for the record, and may wait for the host's loop, so only that
// session's writes wait for it.
func (w *Web) write(s *host.Session, list string, v any) error {
	l, _ := w.locks.LoadOrStore(s.Number(), new(sync.Mutex))
	l.(*sync.Mutex).Lock()
	defer l.(*sync.Mutex).Unlock()
	if err := s.Append(list, v); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	m := w.get(s)
	switch list {
	case "web_name":
		m.name = v.(string)
	case "web_folder":
		m.folder = v.(string)
	case "web_hidden":
		m.hidden = v.(bool)
	}
	return nil
}

// get is a session's meta, read from the record the first time. w.mu is held.
func (w *Web) get(s *host.Session) *meta {
	if m := w.meta[s.Number()]; m != nil {
		return m
	}
	v, at := w.h.File().Latest(), s.Path()
	text := func(path string) string { t, _ := v.Text(at + "." + path); return t }
	m := &meta{name: text("web_name"), folder: text("web_folder"), hidden: text("web_hidden") == "true"}
	if m.name == "" {
		m.name = text("name")
	}
	m.since = changed(v, at)
	if p := lastJob(v, at); p > 0 {
		if _, _, cancel, ok := s.Output(p, func([]byte) {}); ok {
			cancel()
			m.running = []int{p}
		}
	}
	w.meta[s.Number()] = m
	return m
}

// lastJob is the number of a session's last job, from 1, if it is among its
// last 64 programs; a job's watchdog programs come after it. 0: none.
func lastJob(v *trak.View, at string) int {
	l, err := v.List(at + ".programs")
	if err != nil {
		return 0
	}
	for i := l.Len(); i > 0 && i+64 > l.Len(); i-- {
		if kind, _ := v.Text(fmt.Sprintf("%s.programs.%d.kind", at, i-1)); kind == "job" {
			return int(i)
		}
	}
	return 0
}

// changed is when the kernel's state was last recorded, or the session made.
func changed(v *trak.View, at string) int64 {
	type created struct {
		Created trak.Append `trak:",created"`
	}
	if l, err := v.List(at + ".kernel"); err == nil && l.Len() > 0 {
		if xs, err := trak.Items[created](l, l.Len()-1, l.Len()); err == nil && len(xs) == 1 {
			return xs[0].Created.Time.UnixMilli()
		}
	}
	if o, err := v.Object(at); err == nil {
		if a, err := o.Created(); err == nil {
			return a.Time.UnixMilli()
		}
	}
	return 0
}

// Session is one session as the API shows it.
type Session struct {
	ID      string `json:"id"`
	N       int    `json:"n"`
	Name    string `json:"name"`
	State   string `json:"state"`
	Since   int64  `json:"since"` // ms since 1970
	Folder  string `json:"folder"`
	Hidden  bool   `json:"hidden"`
	Error   string `json:"error,omitempty"`   // why a broken session stopped
	Program int    `json:"program,omitempty"` // the program that runs, if one does
	Doing   string `json:"doing,omitempty"`   // its first line
}

func (w *Web) status(s *host.Session) Session {
	w.mu.Lock()
	m := *w.get(s)
	w.mu.Unlock()
	out := Session{ID: strconv.Itoa(s.Number()), N: s.Number(), Name: m.name, State: s.State(), Since: m.since,
		Folder: m.folder, Hidden: m.hidden}
	if out.Name == "" {
		out.Name = "Session " + out.ID
	}
	if err := s.Err(); err != nil {
		out.Error = err.Error()
	}
	if len(m.running) > 0 {
		out.Program = m.running[len(m.running)-1]
		path := fmt.Sprintf("%s.programs.%d.text", s.Path(), out.Program-1)
		if l, err := w.h.File().Latest().Value(path); err == nil {
			head, _ := l.Head(300)
			out.Doing, _, _ = strings.Cut(strings.TrimSpace(strings.ToValidUTF8(string(head), "")), "\n")
		}
	}
	return out
}

var columns = []map[string]any{
	{"name": "n", "label": "#", "kind": "num", "sortable": true, "priority": 2},
	{"name": "name", "label": "Name", "sortable": true, "priority": 1},
	{"name": "state", "label": "State", "kind": "state", "sortable": true, "priority": 1},
	{"name": "folder", "label": "Folder", "sortable": true, "priority": 3},
	{"name": "since", "label": "Since", "kind": "time", "sortable": true, "priority": 4},
	{"name": "hidden", "label": "Hidden", "sortable": true, "priority": 5},
}

// list answers a page of the sessions in the table widget's protocol:
// ?offset=&limit=&sort=&q=, and hidden=1 to show hidden ones, folder=F for F
// and the folders in it.
func (w *Web) list(rw http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	offset, _ := strconv.Atoi(q.Get("offset"))
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit <= 0 {
		limit = 100
	}
	limit, offset = min(limit, 500), max(offset, 0)
	search, folder := strings.ToLower(q.Get("q")), strings.Trim(q.Get("folder"), "/")
	var all []Session
	for _, s := range w.h.Sessions() {
		x := w.status(s)
		text := strings.ToLower(fmt.Sprint(x.N, " ", x.Name, " ", x.State, " ", x.Folder))
		if x.Hidden && q.Get("hidden") != "1" || !strings.Contains(text, search) ||
			folder != "" && x.Folder != folder && !strings.HasPrefix(x.Folder, folder+"/") {
			continue
		}
		all = append(all, x)
	}
	key, desc := strings.CutPrefix(q.Get("sort"), "-")
	less := map[string]func(a, b Session) bool{
		"name":   func(a, b Session) bool { return strings.ToLower(a.Name) < strings.ToLower(b.Name) },
		"state":  func(a, b Session) bool { return a.State < b.State },
		"folder": func(a, b Session) bool { return a.Folder < b.Folder },
		"since":  func(a, b Session) bool { return a.Since < b.Since },
		"hidden": func(a, b Session) bool { return !a.Hidden && b.Hidden },
	}[key]
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if less != nil && (less(a, b) || less(b, a)) {
			return less(a, b) != desc
		}
		return (a.N < b.N) != (desc && less == nil) // ties in their order
	})
	rows := []map[string]any{}
	for _, x := range all[min(offset, len(all)):min(offset+limit, len(all))] {
		hidden := ""
		if x.Hidden {
			hidden = "hidden"
		}
		rows = append(rows, map[string]any{"id": x.ID, "cells": map[string]any{
			"n": x.N, "name": x.Name, "state": x.State, "folder": x.Folder, "since": x.Since, "hidden": hidden}})
	}
	answer(rw, http.StatusOK, map[string]any{"total": len(all), "columns": columns, "rows": rows}, nil)
}
