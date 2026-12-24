package secret

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

//go:embed secret.js
var widget []byte

// Handler is the person's side. The application mounts it behind guard,
// with the prefix stripped:
//
//	GET  /            the waiting questions, as JSON
//	GET  /events      server-sent events: a question started or stopped waiting
//	GET  /secret.js   the widget
//	POST /answer?id=  the body, as it is, is the answer
//	POST /accept?id=  trust the host key
//	POST /cancel?id=  refuse, or cancel
//
// A POST needs the header X-Bittle: 1, which no form can send.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodGet {
			switch r.URL.Path {
			case "", "/":
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(s.Pending())
			case "/events":
				s.stream(w, r)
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
			v = buf[:n]
		case "/accept":
			v = []byte("yes")
		case "/cancel":
		default:
			http.NotFound(w, r)
			return
		}
		if !s.reply(id, v) {
			clear(v)
			http.Error(w, "no such question is waiting", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	f, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no streaming", http.StatusInternalServerError)
		return
	}
	ch := make(chan Event, 16)
	s.mu.Lock()
	s.subs[ch] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	beat := time.NewTicker(15 * time.Second)
	defer beat.Stop()
	w.Write([]byte(": hello\n\n"))
	for {
		f.Flush()
		select {
		case e := <-ch:
			b, _ := json.Marshal(e)
			w.Write([]byte("data: " + string(b) + "\n\n"))
		case <-beat.C:
			w.Write([]byte(": beat\n\n"))
		case <-r.Context().Done():
			return
		}
	}
}
