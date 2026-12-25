package main

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

func cardsHTTP(h *host.Host, w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.URL.Query().Get("session"))
	s := h.Session(n)
	if s == nil {
		http.Error(w, "no such session", 404)
		return
	}
	out := []Card{}
	l, err := h.File().Latest().List(s.Path() + ".cards")
	if err == nil {
		out, err = trak.Items[Card](l, 0, l.Len())
	}
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
