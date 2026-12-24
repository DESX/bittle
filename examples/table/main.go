// Command table is the example host of the table widget: a page with one
// <bittle-table>, over a generated endpoint of rows that sorts and searches.
// The page is sent with the strict CSP that guard sends.
//
//	go run ./examples/table            # from the repository's root
//	go run ./examples/table -rows 1000000
package main

import (
	"cmp"
	"embed"
	"encoding/json"
	"flag"
	"log"
	"math/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed index.html page.css app.js
var page embed.FS

type column struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Kind     string `json:"kind,omitempty"`
	Sortable bool   `json:"sortable,omitempty"`
	Priority int    `json:"priority"`
}

type row struct {
	id, name, state, folder string
	turns                   int
	updated                 int64
	text                    string // what a search looks in, in lower case
}

// MarshalJSON gives a row as table.js reads it: {id, cells: {name: value}}.
func (r row) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID    string         `json:"id"`
		Cells map[string]any `json:"cells"`
	}{r.id, map[string]any{"name": r.name, "state": r.state, "folder": r.folder, "turns": r.turns, "updated": r.updated}})
}

var columns = []column{
	{"name", "Name", "text", true, 0},
	{"state", "State", "state", true, 1},
	{"folder", "Folder", "text", true, 4},
	{"turns", "Turns", "num", true, 3},
	{"updated", "Updated", "time", true, 2},
}

// compare orders two rows by one column.
var compare = map[string]func(a, b *row) int{
	"name":    func(a, b *row) int { return cmp.Compare(a.name, b.name) },
	"state":   func(a, b *row) int { return cmp.Compare(a.state, b.state) },
	"folder":  func(a, b *row) int { return cmp.Compare(a.folder, b.folder) },
	"turns":   func(a, b *row) int { return cmp.Compare(a.turns, b.turns) },
	"updated": func(a, b *row) int { return cmp.Compare(a.updated, b.updated) },
}

var states = []string{"idle", "generating", "bash", "watchdog", "approval", "waiting", "done", "trouble", "failing", "stopped"}
var words = []string{"alpha", "bravo", "cedar", "delta", "ember", "fjord", "grove", "harbor", "iris", "juniper", "kelp", "lumen"}

func generate(n int) []row {
	r := rand.New(rand.NewSource(1))
	now := time.Now().UnixMilli()
	rows := make([]row, n)
	for i := range rows {
		name := words[r.Intn(len(words))] + " " + words[r.Intn(len(words))] + " " + strconv.Itoa(i+1)
		folder := "/work/" + words[r.Intn(len(words))]
		rows[i] = row{
			id: "s" + strconv.Itoa(i+1), name: name, state: states[r.Intn(len(states))], folder: folder,
			turns: r.Intn(5000), updated: now - r.Int63n(30*24*3600*1000),
			text: strings.ToLower(name + " " + folder),
		}
	}
	return rows
}

// table answers ?offset=&limit=&sort=&q= from rows. The order of each column is
// worked out the first time it is asked for, and kept; the last search is kept
// too, so scrolling through it is cheap.
func table(rows []row) http.HandlerFunc {
	all := make([]int, len(rows))
	for i := range all {
		all[i] = i
	}
	orders := map[string][]int{"": all}
	var mu sync.Mutex
	var lastKey string
	var last []int
	return func(w http.ResponseWriter, r *http.Request) {
		v := r.URL.Query()
		offset, _ := strconv.Atoi(v.Get("offset"))
		limit, _ := strconv.Atoi(v.Get("limit"))
		limit = max(0, min(limit, 10000))
		by, q := v.Get("sort"), strings.ToLower(v.Get("q"))
		desc := strings.HasPrefix(by, "-")
		name := strings.TrimPrefix(by, "-")
		less, ok := compare[name]
		if !ok && name != "" {
			http.Error(w, "no such column: "+by, http.StatusBadRequest)
			return
		}
		mu.Lock()
		order, ok := orders[name]
		if !ok {
			order = append([]int(nil), all...)
			slices.SortFunc(order, func(i, j int) int { return cmp.Or(less(&rows[i], &rows[j]), cmp.Compare(i, j)) }) // ties keep their place
			orders[name] = order
		}
		if key := by + "\x00" + q; key != lastKey {
			last = make([]int, 0, len(order))
			for k := range order {
				if desc {
					k = len(order) - 1 - k
				}
				if q == "" || strings.Contains(rows[order[k]].text, q) {
					last = append(last, order[k])
				}
			}
			lastKey = key
		}
		picked := last
		mu.Unlock()
		out := struct {
			Total   int      `json:"total"`
			Columns []column `json:"columns"`
			Rows    []row    `json:"rows"`
		}{len(picked), columns, []row{}}
		for k := max(0, offset); k < min(len(picked), offset+limit); k++ {
			out.Rows = append(out.Rows, rows[picked[k]])
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "where to listen")
	n := flag.Int("rows", 100000, "how many rows to make up")
	widgets := flag.String("widgets", "widgets", "the folder of the widgets")
	flag.Parse()
	if _, err := os.Stat(filepath.Join(*widgets, "table.js")); err != nil {
		log.Fatalf("no widgets in %s: run this from the repository's root, or give -widgets", *widgets)
	}

	mux := http.NewServeMux()
	mux.Handle("/widgets/", http.StripPrefix("/widgets/", http.FileServer(http.Dir(*widgets))))
	mux.Handle("/rows", table(generate(*n)))
	mux.Handle("/", http.FileServerFS(page))
	strict := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		mux.ServeHTTP(w, r)
	})
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("http://%s/", l.Addr()) // the e2e test reads this line; with -addr 127.0.0.1:0 the port is free
	log.Fatal(http.Serve(l, strict))
}
