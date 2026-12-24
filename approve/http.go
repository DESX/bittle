package approve

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/desx/bittle/host"
)

// Handler is the person's door, for the application to mount behind guard
// with its prefix stripped, usually beside web as api/approve/:
//
//	GET  ?session=N         {session, state, pending}: pending is the job that
//	                        waits, {prompt, program, text, since}, or null. In
//	                        state approval with none yet, it waits up to 2 s.
//	POST decide?session=N   {prompt, decision, text?, reason?}: the answer is
//	                        {decision}, as recorded
//
// A POST needs X-Bittle: 1 and a body of at most 1 MiB; an error is
// {"error": ...}, with 409 for a job that does not wait (any more).
func (a *Approve) Handler(h *host.Host) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("session"))
		s := h.Session(n)
		path := strings.TrimPrefix(r.URL.Path, "/")
		post := r.Method == http.MethodPost && path == "decide"
		switch {
		case post && r.Header.Get("X-Bittle") != "1":
			answer(w, http.StatusForbidden, errors.New("a POST needs the header X-Bittle: 1"))
		case !post && (r.Method != http.MethodGet || path != ""):
			answer(w, http.StatusNotFound, errors.New("no such endpoint"))
		case s == nil:
			answer(w, http.StatusNotFound, errors.New("no such session"))
		case post:
			var d struct {
				Prompt int `json:"prompt"`
				Decision
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&d); err != nil {
				answer(w, http.StatusBadRequest, errors.New("the body is not a decision: "+err.Error()))
			} else if err := a.Decide(n, d.Prompt, d.Decision); errors.Is(err, errGone) {
				answer(w, http.StatusConflict, err)
			} else if err != nil {
				answer(w, http.StatusBadRequest, err)
			} else {
				answer(w, http.StatusOK, map[string]string{"decision": d.Decision.Decision})
			}
		default:
			answer(w, http.StatusOK, a.look(r, s))
		}
	})
}

// look is a session's waiting job. The host's state says approval before the
// gate is asked, so a page that follows the state may come a little early.
func (a *Approve) look(r *http.Request, s *host.Session) map[string]any {
	end := time.After(2 * time.Second)
	for {
		a.mu.Lock()
		changed := a.changed
		a.mu.Unlock()
		p, ok := a.Waiting(s.Number())
		state := s.State()
		if ok || state != "approval" {
			v := map[string]any{"session": s.Number(), "state": state, "pending": nil}
			if ok {
				v["pending"] = p
			}
			return v
		}
		select {
		case <-changed:
		case <-time.After(50 * time.Millisecond):
		case <-end:
			return map[string]any{"session": s.Number(), "state": state, "pending": nil}
		case <-r.Context().Done():
			return nil
		}
	}
}

func answer(w http.ResponseWriter, code int, v any) {
	if err, ok := v.(error); ok {
		v = map[string]string{"error": err.Error()}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
