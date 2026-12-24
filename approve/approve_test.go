//go:build unix

package approve

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
)

type rig struct {
	t     *testing.T
	file  string
	model *backend.Fake
	a     *Approve
	h     *host.Host
	srv   *httptest.Server
}

// open opens the host on the rig's file, with a new Approve, as a restart
// would.
func (r *rig) open(o Options) {
	r.t.Helper()
	r.a = New(o)
	h, err := host.Open(host.Options{File: r.file, Gate: r.a.Gate, Modules: []host.Module{r.a.Module()},
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: r.model, Runner: shell.Runner(shell.Options{Workdir: filepath.Dir(r.file)})}, nil
		}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.h = h
	r.srv = httptest.NewServer(http.StripPrefix("/approve/", r.a.Handler(h)))
}

func (r *rig) close() { r.srv.Close(); r.h.Close() }

func newRig(t *testing.T, replies ...string) *rig {
	r := &rig{t: t, file: filepath.Join(t.TempDir(), "record.trak"), model: backend.Replies(replies...)}
	r.open(Options{Default: true})
	t.Cleanup(func() { r.model.Close(); r.close() })
	return r
}

// call is one request to the handler; it returns the code and the JSON.
func (r *rig) call(method, path string, body any, header bool) (int, map[string]any) {
	r.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, r.srv.URL+"/approve/"+path, strings.NewReader(string(b)))
	if header {
		req.Header.Set("X-Bittle", "1")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	var v map[string]any
	json.NewDecoder(res.Body).Decode(&v)
	return res.StatusCode, v
}

// pending waits for session 1's job, through GET.
func (r *rig) pending() map[string]any {
	r.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if code, v := r.call("GET", "?session=1", nil, false); code == 200 && v["pending"] != nil {
			return v["pending"].(map[string]any)
		}
	}
	r.t.Fatal("nothing waits")
	return nil
}

func (r *rig) decide(prompt any, d map[string]any) (int, map[string]any) {
	d["prompt"] = prompt
	return r.call("POST", "decide?session=1", d, true)
}

// asked waits for the model's request n and returns its last message.
func (r *rig) asked(n int) string {
	r.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if a := r.model.Asked(); len(a) >= n {
			m := a[n-1].Messages
			return m[len(m)-1].Text
		}
	}
	r.t.Fatalf("no request %d", n)
	return ""
}

func (r *rig) value(path string) string {
	v, err := r.h.File().Latest().Value("sessions.0." + path)
	if err != nil {
		return "(" + err.Error() + ")"
	}
	return v.String()
}

func (r *rig) count(list string) uint64 {
	l, err := r.h.File().Latest().List("sessions.0." + list)
	if err != nil {
		return 0
	}
	return l.Len()
}

func start(t *testing.T, r *rig) *host.Session {
	s, err := r.h.Start("one")
	if err != nil {
		t.Fatal(err)
	}
	s.Send("user", "go")
	return s
}

func TestDecisions(t *testing.T) {
	for _, c := range []struct {
		name     string
		decision map[string]any
		ran      string // the program that ran; "" none
		told     string // in the next prompt
		record   map[string]string
	}{
		{"approve", map[string]any{"decision": "approve"}, "echo proposed", "Program 1 ended",
			map[string]string{"decision": "approve", "ran": "", "reason": ""}},
		{"edit", map[string]any{"decision": "edit", "text": "echo edited"}, "echo edited", "This ran instead:\n  echo edited",
			map[string]string{"decision": "edit", "ran": "echo edited", "proposed": "echo proposed"}},
		{"edit that changes nothing", map[string]any{"decision": "edit", "text": "echo proposed"}, "echo proposed", "Program 1 ended",
			map[string]string{"decision": "approve", "ran": ""}},
		{"reject with a reason", map[string]any{"decision": "reject", "reason": "not on a Friday"}, "", "the user said no. not on a Friday",
			map[string]string{"decision": "reject", "reason": "not on a Friday"}},
		{"reject", map[string]any{"decision": "reject"}, "", "the user said no.",
			map[string]string{"decision": "reject", "reason": ""}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, "echo proposed")
			start(t, r)
			p := r.pending()
			if p["text"] != "echo proposed" || p["prompt"] != 1.0 || p["program"] != 1.0 {
				t.Errorf("pending: %v", p)
			}
			if code, v := r.decide(p["prompt"], c.decision); code != 200 {
				t.Fatalf("%d %v", code, v)
			}
			if told := r.asked(2); !strings.Contains(told, c.told) {
				t.Errorf("the model was told %q", told)
			}
			if got := r.value("programs.0.text"); (c.ran == "") != strings.HasPrefix(got, "(") || c.ran != "" && got != c.ran {
				t.Errorf("ran %q, want %q", got, c.ran)
			}
			if r.count("approvals") != 1 {
				t.Fatalf("%d approvals", r.count("approvals"))
			}
			for k, want := range c.record {
				if got := r.value("approvals.0." + k); got != want {
					t.Errorf("approvals.0.%s = %q, want %q", k, got, want)
				}
			}
			if _, ok := r.a.Waiting(1); ok {
				t.Error("still waiting")
			}
		})
	}
}

// Every bad request is refused, and the job still waits for a good one.
func TestRefused(t *testing.T) {
	r := newRig(t, "echo proposed")
	start(t, r)
	p := r.pending()
	for _, c := range []struct {
		name   string
		path   string
		body   map[string]any
		header bool
		code   int
	}{
		{"without X-Bittle", "decide?session=1", map[string]any{"prompt": 1, "decision": "approve"}, false, 403},
		{"a wrong number", "decide?session=1", map[string]any{"prompt": 2, "decision": "approve"}, true, 409},
		{"no number", "decide?session=1", map[string]any{"decision": "approve"}, true, 409},
		{"another session", "decide?session=2", map[string]any{"prompt": 1, "decision": "approve"}, true, 404},
		{"no such decision", "decide?session=1", map[string]any{"prompt": 1, "decision": "yes"}, true, 400},
		{"an empty edit", "decide?session=1", map[string]any{"prompt": 1, "decision": "edit"}, true, 400},
		{"a long reason", "decide?session=1", map[string]any{"prompt": 1, "decision": "reject", "reason": strings.Repeat("x", MaxReason+1)}, true, 400},
		{"another path", "approve?session=1", map[string]any{"prompt": 1, "decision": "approve"}, true, 404},
	} {
		if code, v := r.call("POST", c.path, c.body, c.header); code != c.code || v["error"] == nil {
			t.Errorf("%s: %d %v, want %d and an error", c.name, code, v, c.code)
		}
	}
	if _, ok := r.a.Waiting(1); !ok || r.count("programs") != 0 || r.count("approvals") != 0 {
		t.Fatal("a refused request decided")
	}
	if code, _ := r.decide(p["prompt"], map[string]any{"decision": "approve"}); code != 200 {
		t.Fatal("the good one was refused")
	}
	// The same decision again names a job that no longer waits.
	if code, v := r.decide(p["prompt"], map[string]any{"decision": "reject"}); code != 409 {
		t.Errorf("a second decision: %d %v", code, v)
	}
	r.asked(2)
	if r.count("approvals") != 1 || r.value("approvals.0.decision") != "approve" {
		t.Errorf("approvals: %d", r.count("approvals"))
	}
}

// Stop while a job waits ends it, records no decision, and a late decision
// is refused.
func TestStopWhilePending(t *testing.T) {
	r := newRig(t, "echo proposed")
	s := start(t, r)
	p := r.pending()
	s.Stop()
	for end := time.Now().Add(5 * time.Second); s.State() != "idle" && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	if _, ok := r.a.Waiting(1); ok || s.State() != "idle" {
		t.Fatalf("%s, and still waiting: %v", s.State(), ok)
	}
	if code, _ := r.decide(p["prompt"], map[string]any{"decision": "approve"}); code != 409 {
		t.Errorf("a decision after the stop: %d", code)
	}
	s.Send("user", "again")
	if told := r.asked(2); !strings.Contains(told, "stopped while it waited for approval") {
		t.Errorf("told %q", told)
	}
	if r.count("approvals") != 0 || r.count("programs") != 0 {
		t.Error("the stop decided")
	}
}

// A message while a job waits leaves it waiting; the model gets the message
// with the program's end.
func TestMessageWhilePending(t *testing.T) {
	r := newRig(t, "echo proposed")
	s := start(t, r)
	p := r.pending()
	s.Send("user", "while you wait")
	time.Sleep(200 * time.Millisecond)
	if q := r.pending(); q["prompt"] != p["prompt"] || len(r.model.Asked()) != 1 {
		t.Fatalf("the message changed what waits: %v, %d requests", q, len(r.model.Asked()))
	}
	r.decide(p["prompt"], map[string]any{"decision": "approve"})
	if told := r.asked(2); !strings.Contains(told, "user: while you wait") || !strings.Contains(told, "proposed") {
		t.Errorf("told %q", told)
	}
}

// A job that waits when the host stops waits again when it opens, under the
// same number, and runs once approved.
func TestRestartWhilePending(t *testing.T) {
	r := newRig(t, "echo proposed")
	start(t, r)
	p := r.pending()
	r.close()
	r.open(Options{Default: true})
	q := r.pending()
	if q["prompt"] != p["prompt"] || q["program"] != p["program"] || q["text"] != p["text"] {
		t.Fatalf("after the restart %v, before %v", q, p)
	}
	if code, v := r.decide(p["prompt"], map[string]any{"decision": "approve"}); code != 200 {
		t.Fatalf("%d %v", code, v)
	}
	if told := r.asked(2); !strings.Contains(told, "Program 1 ended") || strings.Contains(told, "not run") {
		t.Errorf("told %q", told)
	}
}

// With approval mode off for a session, its jobs run at once.
func TestOff(t *testing.T) {
	for _, c := range []struct {
		o    Options
		held bool
	}{
		{Options{}, false},
		{Options{Default: true, On: func(s *host.Session) bool { return s.Number() != 1 }}, false},
		{Options{On: func(s *host.Session) bool { return s.Number() == 1 }}, true},
	} {
		t.Run(fmt.Sprint(c.held), func(t *testing.T) {
			r := newRig(t, "echo proposed")
			r.close()
			r.open(c.o)
			start(t, r)
			if c.held {
				r.pending()
				return
			}
			r.asked(2)
			if r.count("programs") != 1 || r.count("approvals") != 0 {
				t.Error("held")
			}
		})
	}
}
