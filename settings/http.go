package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

// Item is a setting as the editor shows it in one scope.
type Item struct {
	Setting
	Value string `json:"value"` // as it resolves in this scope
	Own   bool   `json:"own"`   // set in this scope, not inherited
	Base  string `json:"base"`  // what it would be without this scope's own: the defaults' value, or the declared default
}

// Page is a scope's settings.
type Page struct {
	Scope    string `json:"scope"`
	Session  int    `json:"session,omitempty"`
	Settings []Item `json:"settings"`
}

// Page lists the settings of a scope with their values.
func (s *Settings) Page(scope string, n int) (Page, error) {
	if scope != "global" && scope != "defaults" && scope != "session" {
		return Page{}, fmt.Errorf("the scope %q is not global, defaults or session", scope)
	}
	if scope == "session" && s.h.Session(n) == nil {
		return Page{}, fmt.Errorf("no session %d", n)
	}
	if scope != "session" {
		n = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.values(n)
	p := Page{Scope: scope, Session: n, Settings: []Item{}}
	for _, d := range s.defs {
		if d.Global != (scope == "global") {
			continue
		}
		it := Item{Setting: d, Value: v[d.Name], Base: d.Default}
		switch scope {
		case "global":
			_, it.Own = s.global[d.Name]
		case "defaults":
			_, it.Own = s.defaults[d.Name]
		default:
			_, it.Own = s.own[n][d.Name]
			if dv, ok := s.defaults[d.Name]; ok {
				it.Base = dv
			}
		}
		p.Settings = append(p.Settings, it)
	}
	return p, nil
}

// Handler serves the settings, to be mounted behind guard with
// http.StripPrefix, usually beside web as its "settings/":
//
//	GET  values?scope=global|defaults|session&session=N   a Page
//	POST set   {scope, session?, name, value}             the scope's Page; 400 if the value is refused
//	POST reset {scope, session?, name}                    the scope's Page
//	POST start {name, values?}                            201 and {n, name}: a session with its own values
//
// Every POST needs X-Bittle: 1 and a body of at most 1 MiB; an error is
// {"error": ...}.
func (s *Settings) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /values", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("session"))
		p, err := s.Page(r.URL.Query().Get("scope"), n)
		answer(w, http.StatusOK, p, err)
	})
	m.HandleFunc("POST /set", post(func(b body) (any, error) {
		if err := s.Set(b.Scope, b.Session, b.Name, b.Value); err != nil {
			return nil, err
		}
		return s.Page(b.Scope, b.Session)
	}))
	m.HandleFunc("POST /reset", post(func(b body) (any, error) {
		if err := s.Reset(b.Scope, b.Session, b.Name); err != nil {
			return nil, err
		}
		return s.Page(b.Scope, b.Session)
	}))
	m.HandleFunc("POST /start", post(func(b body) (any, error) {
		sess, err := s.Start(b.Name, b.Values)
		if err != nil {
			return nil, err
		}
		return map[string]any{"n": sess.Number(), "name": b.Name}, nil
	}))
	return m
}

type body struct {
	Scope, Name, Value string
	Session            int
	Values             map[string]string
}

// post reads a POST's JSON body, after the X-Bittle check.
func post(f func(b body) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Bittle") != "1" {
			answer(w, http.StatusForbidden, nil, errors.New("a POST needs the header X-Bittle: 1"))
			return
		}
		var b body
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b); err != nil {
			answer(w, http.StatusBadRequest, nil, fmt.Errorf("the body must be a JSON object: %w", err))
			return
		}
		v, err := f(b)
		code := http.StatusOK
		if r.URL.Path == "/start" {
			code = http.StatusCreated
		}
		answer(w, code, v, err)
	}
}

// answer writes v as JSON, or err as {"error": ...}, with 400 for a code
// that was not one already.
func answer(w http.ResponseWriter, code int, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		code, v = max(code, http.StatusBadRequest), map[string]string{"error": err.Error()}
	}
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
