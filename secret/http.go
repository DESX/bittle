package secret

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
)

//go:embed secret.js
var widget []byte

// Handler is the person's side. The application mounts it behind guard,
// with the prefix stripped:
//
//	GET  /            the waiting questions, as JSON
//	GET  /secret.js   the widget
//	POST /answer?id=  the body, as it is, is the answer (a secret question only)
//	POST /accept?id=  trust the host key (a host-key question only)
//	POST /cancel?id=  refuse, or cancel, or dismiss a notice
//
// An id is the one question's that the person saw: an answer typed for a
// question that has ended is refused, never given to the next.
// A POST needs the header X-Bittle: 1, which no form can send.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodGet {
			switch r.URL.Path {
			case "", "/":
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(s.Pending())
			case "/secret.js":
				w.Header().Set("Content-Type", "text/javascript")
				w.Write(widget)
			default:
				http.NotFound(w, r)
			}
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("X-Bittle") != "1" {
			http.Error(w, "not allowed", http.StatusMethodNotAllowed)
			return
		}
		id := r.URL.Query().Get("id")
		var v []byte
		var kinds []string
		switch r.URL.Path {
		case "/answer":
			// Read into one buffer that the question zeroes after use.
			buf := make([]byte, maxValue+1)
			n, _ := io.ReadFull(io.LimitReader(r.Body, maxValue+1), buf)
			for _, b := range buf[:n] {
				if b == '\n' || b == '\r' || b == 0 {
					n = maxValue + 1
				}
			}
			if n == 0 || n > maxValue {
				clear(buf)
				http.Error(w, "the answer must be 1 to 4096 bytes on one line", http.StatusBadRequest)
				return
			}
			v, kinds = buf[:n], []string{KindSecret}
		case "/accept":
			v, kinds = []byte("yes"), []string{KindHostKey, KindNewKeyType, KindChangedKey}
		case "/cancel":
			kinds = []string{KindSecret, KindHostKey, KindNewKeyType, KindChangedKey, KindNotice}
		default:
			http.NotFound(w, r)
			return
		}
		if !s.reply(id, v, kinds...) {
			clear(v)
			http.Error(w, "no such question is waiting", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
