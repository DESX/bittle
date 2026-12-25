package approve

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

// Handler is the person's door, for the application to mount behind guard
// with its prefix stripped, usually beside web as api/approve/:
//
//	GET  ?session=N         {session, state, pending, decided}: pending is the
//	                        job that waits, {prompt, program, text, since,
//	                        checked}, or null; decided counts the approvals.
//	                        In state approval with none yet, it waits up to 2 s.
//	GET  decisions?session=N&offset=O&limit=L
//	                        a table page {total, rows: [{id, cells}]} of the
//	                        approvals, the latest first; cells is a Record
//	POST decide?session=N   {prompt, decision, text?, reason?}: the answer is
//	                        {decision}, as recorded
//
// A POST needs X-Bittle: 1 and a body of at most 1 MiB; an error is
// {"error": ...}, with 409 for a job that does not wait (any more) and 422
// for an edit that bash -n refused.
func (a *Approve) Handler(h *host.Host) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("session"))
		s := h.Session(n)
		path := strings.TrimPrefix(r.URL.Path, "/")
		post := r.Method == http.MethodPost && path == "decide"
		switch {
		case post && r.Header.Get("X-Bittle") != "1":
			answer(w, http.StatusForbidden, errors.New("a POST needs the header X-Bittle: 1"))
		case !post && (r.Method != http.MethodGet || path != "" && path != "decisions"):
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
			} else if err, syntax := a.Decide(n, d.Prompt, d.Decision), new(SyntaxError); errors.Is(err, errGone) {
				answer(w, http.StatusConflict, err)
			} else if errors.As(err, &syntax) {
				answer(w, http.StatusUnprocessableEntity, err)
			} else if err != nil {
				answer(w, http.StatusBadRequest, err)
			} else {
				answer(w, http.StatusOK, map[string]string{"decision": d.Decision.Decision})
			}
		case path == "decisions":
			page(w, r, h, s)
		default:
			answer(w, http.StatusOK, a.look(r, h, s))
		}
	})
}

// page answers a page of session s's decisions, the latest first: row i is
// item total-1-i, and its id the item's place in the list, from 1. The list
// is short, a few hundred items over a session's life.
func page(w http.ResponseWriter, r *http.Request, h *host.Host, s *host.Session) {
	q := r.URL.Query()
	offset, _ := strconv.Atoi(q.Get("offset"))
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit <= 0 || limit > 200 {
		limit = 200
	}
	l, err := h.File().Latest().List(s.Path() + ".approvals")
	if err != nil {
		answer(w, http.StatusInternalServerError, err)
		return
	}
	total := int(l.Len())
	hi := min(max(total-offset, 0), total)
	lo := max(hi-limit, 0)
	items, err := trak.Items[Record](l, uint64(lo), uint64(hi))
	if err != nil {
		answer(w, http.StatusInternalServerError, err)
		return
	}
	rows := make([]map[string]any, len(items))
	for i, it := range items {
		rows[len(items)-1-i] = map[string]any{"id": strconv.Itoa(lo + i + 1), "cells": it}
	}
	answer(w, http.StatusOK, map[string]any{"total": total, "rows": rows})
}

// look is a session's waiting job. The host's state says approval before the
// gate is asked, so a page that follows the state may come a little early.
func (a *Approve) look(r *http.Request, h *host.Host, s *host.Session) map[string]any {
	v := map[string]any{"session": s.Number(), "decided": 0}
	if l, err := h.File().Latest().List(s.Path() + ".approvals"); err == nil {
		v["decided"] = l.Len()
	}
	for end := time.Now().Add(2 * time.Second); ; {
		p, ok := a.Waiting(s.Number())
		v["state"], v["pending"] = s.State(), nil
		if ok {
			v["pending"] = p
		}
		if ok || v["state"] != "approval" || time.Now().After(end) || r.Context().Err() != nil {
			return v
		}
		time.Sleep(25 * time.Millisecond)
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
