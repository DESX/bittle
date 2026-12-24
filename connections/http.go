package connections

import (
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// Widgets holds connections.js, the <bittle-connections> widget, for
// widgets.Handler.
//
//go:embed connections.js
var Widgets embed.FS

// Handler is the person's side, for the application to mount behind guard
// with http.StripPrefix. Every POST needs X-Bittle: 1; an error is
// {"error": ...}. A typed login comes in a POST body only and is never
// answered back.
func (c *Connections) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /connections", func(w http.ResponseWriter, r *http.Request) { answer(w, http.StatusOK, c.page(r), nil) })
	m.HandleFunc("GET /connections/{name}", func(w http.ResponseWriter, r *http.Request) {
		v, err := c.Get(r.PathValue("name"))
		answer(w, http.StatusNotFound, v, err)
	})
	put := func(w http.ResponseWriter, r *http.Request) {
		var d Def
		if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
			answer(w, http.StatusBadRequest, nil, errors.New("the body must be a JSON object: a definition"))
			return
		}
		v, err := c.Put(r.PathValue("name"), d)
		code := http.StatusOK
		if r.PathValue("name") == "" {
			code = http.StatusCreated
		}
		if err != nil {
			code = http.StatusBadRequest
		}
		answer(w, code, v, err)
	}
	m.HandleFunc("POST /connections", post(put))
	m.HandleFunc("POST /connections/{name}", post(put))
	m.HandleFunc("POST /connections/{name}/delete", post(func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusBadRequest, map[string]bool{"deleted": true}, c.Delete(r.PathValue("name")))
	}))
	m.HandleFunc("POST /connections/{name}/login", post(func(w http.ResponseWriter, r *http.Request) {
		var typed map[string]string
		if err := json.NewDecoder(r.Body).Decode(&typed); err != nil {
			answer(w, http.StatusBadRequest, nil, errors.New("the body must be a JSON object of strings"))
			return
		}
		v, err := c.Login(r.Context(), r.PathValue("name"), typed)
		answer(w, http.StatusBadRequest, v, err)
	}))
	m.HandleFunc("POST /connections/{name}/logout", post(func(w http.ResponseWriter, r *http.Request) {
		v, err := c.Logout(r.PathValue("name"))
		answer(w, http.StatusNotFound, v, err)
	}))
	m.HandleFunc("POST /connections/{name}/check", post(func(w http.ResponseWriter, r *http.Request) {
		v, err := c.Check(r.Context(), r.PathValue("name"))
		answer(w, http.StatusNotFound, v, err)
	}))
	return m
}

// Page is a table page: {total, columns, rows}, with what the widget needs.
type Page struct {
	Total   int                `json:"total"`
	Columns []map[string]any   `json:"columns"`
	Rows    []Row              `json:"rows"`
	Methods map[string][]Field `json:"methods"` // the typed fields of each method that has any
}

// Row is one connection in a page.
type Row struct {
	ID    string     `json:"id"`
	Cells Connection `json:"cells"`
}

var columns = []map[string]any{
	{"name": "name", "label": "Name"}, {"name": "state", "label": "State", "kind": "state"},
	{"name": "model", "label": "Model"}, {"name": "url", "label": "URL"}, {"name": "method", "label": "Login"},
	{"name": "error", "label": "Last error"},
}

// page answers ?offset=&limit=&q= in name order; q keeps the connections
// whose name, URL, model or state holds it.
func (c *Connections) page(r *http.Request) Page {
	q := strings.ToLower(r.FormValue("q"))
	all := []Row{}
	for _, v := range c.List() {
		if q == "" || strings.Contains(strings.ToLower(v.Name+" "+v.URL+" "+v.Model+" "+v.State), q) {
			all = append(all, Row{v.Name, v})
		}
	}
	off, _ := strconv.Atoi(r.FormValue("offset"))
	limit, err := strconv.Atoi(r.FormValue("limit"))
	if err != nil || limit <= 0 || limit > 1000 {
		limit = 1000
	}
	off = min(max(off, 0), len(all))
	return Page{Total: len(all), Columns: columns, Rows: all[off:min(off+limit, len(all))], Methods: typed}
}

// answer writes v as JSON, or err as {"error": ...} with code.
func answer(w http.ResponseWriter, code int, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		v = map[string]string{"error": err.Error()}
	} else if code >= 400 {
		code = http.StatusOK
	}
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// post refuses a request without X-Bittle: 1, a header a form can't send.
func post(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Bittle") != "1" {
			answer(w, http.StatusForbidden, nil, errors.New("a POST needs the header X-Bittle: 1"))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		next(w, r)
	}
}
