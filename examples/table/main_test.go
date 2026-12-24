package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// The endpoint pages, sorts both ways and searches, as table.js expects.
func TestTable(t *testing.T) {
	h := table(generate(5000))
	get := func(query string) (out struct {
		Total int
		Rows  []struct {
			ID    string
			Cells map[string]any
		}
	}) {
		w := httptest.NewRecorder()
		h(w, httptest.NewRequest("GET", "/rows?"+query, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", query, w.Code, w.Body)
		}
		json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	up, down := get("offset=0&limit=100&sort=turns"), get("offset=4900&limit=100&sort=-turns")
	if up.Total != 5000 || len(up.Rows) != 100 || len(down.Rows) != 100 {
		t.Fatalf("total %d, rows %d and %d", up.Total, len(up.Rows), len(down.Rows))
	}
	for i := 1; i < 100; i++ {
		if up.Rows[i].Cells["turns"].(float64) < up.Rows[i-1].Cells["turns"].(float64) {
			t.Fatal("not sorted by turns")
		}
	}
	if up.Rows[0].Cells["turns"] != down.Rows[99].Cells["turns"] {
		t.Fatal("the other way round does not end where the first begins")
	}
	found := get("offset=0&limit=5000&q=KELP")
	if found.Total == 0 || found.Total == 5000 || len(found.Rows) != found.Total {
		t.Fatalf("search found %d", found.Total)
	}
	for _, r := range found.Rows {
		if !strings.Contains(strings.ToLower(r.Cells["name"].(string)+r.Cells["folder"].(string)), "kelp") {
			t.Fatalf("%s does not hold the search", r.ID)
		}
	}
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("GET", "/rows?sort=nosuch", nil))
	if w.Code != 400 {
		t.Fatal("an unknown column is not refused")
	}
}
