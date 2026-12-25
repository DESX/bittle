//go:build unix

package approve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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

// check reads an edit with bash -n and never runs it, nor BASH_ENV's file.
func TestCheck(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	env := filepath.Join(dir, "env.sh")
	if err := os.WriteFile(env, []byte("touch "+ran+"-env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASH_ENV", env)
	t.Setenv("ENV", env)
	for _, c := range []struct {
		name, bash, program string
		err                 string // in the message; "" none
	}{
		{"fine", "bash", "echo hi\ntouch " + ran, ""},
		{"an unclosed if", "bash", "touch " + ran + "\nif true; then echo x", "unexpected end of file"},
		{"a stray fi", "bash", "echo a\nfi\ntouch " + ran, "line 2"},
		{"an unclosed quote", "bash", "touch " + ran + "\necho 'x", "unexpected EOF"},
		{"extglob, as a program that turns it on runs", "bash", "shopt -s extglob\nls !(x) >/dev/null", ""},
		{"a heredoc", "bash", "cat <<'E'\nif (\nE", ""},
		{"no check", "", "if (", ""},
		{"no bash", filepath.Join(dir, "nobash"), "echo hi", "could not check it"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := check(c.bash, c.program)
			var syntax *SyntaxError
			if c.err == "" && err != nil || c.err != "" && (!errors.As(err, &syntax) || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("%v, want %q", err, c.err)
			}
			if m, _ := filepath.Glob(ran + "*"); len(m) > 0 {
				t.Errorf("it ran: %v", m)
			}
		})
	}
}

// A wrapper named bash that leaves a program holding stderr open, or hangs
// with it, does not hold the check up: WaitDelay stops waiting for the
// pipe, and the timeout kills the wrapper's process group.
func TestCheckWrapper(t *testing.T) {
	defer func(d time.Duration) { checkTimeout = d }(checkTimeout)
	dir := t.TempDir()
	pid := filepath.Join(dir, "pid")
	for _, c := range []struct {
		name, script string
		err          string        // in the message; "" none
		timeout      time.Duration // checkTimeout
		killed       bool          // the program it left is gone
	}{
		{"exits, a child keeps stderr", "sleep 5 & exit 0", "", 2500 * time.Millisecond, false},
		{"fails, a child keeps stderr", "sleep 5 & echo 'line 1: bad' >&2; exit 2", "line 1: bad", 2500 * time.Millisecond, false},
		{"hangs with a child", "sleep 30 & echo $! >" + pid + "; wait", "could not check it", 500 * time.Millisecond, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			bash := filepath.Join(dir, "bash")
			if err := os.WriteFile(bash, []byte("#!/bin/sh\n"+c.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			checkTimeout = c.timeout
			began := time.Now()
			err := check(bash, "echo hi")
			if d := time.Since(began); d > 3*time.Second {
				t.Errorf("took %v", d)
			}
			var syntax *SyntaxError
			if c.err == "" && err != nil || c.err != "" && (!errors.As(err, &syntax) || !strings.Contains(err.Error(), c.err)) {
				t.Errorf("%v, want %q", err, c.err)
			}
			if !c.killed {
				return
			}
			b, err := os.ReadFile(pid)
			if err != nil {
				t.Fatal(err)
			}
			n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			for i := 0; ; i++ {
				// Signal 0 finds a process; a zombie is gone but for its parent.
				if p, _ := os.FindProcess(n); p == nil || p.Signal(syscall.Signal(0)) != nil || zombie(n) {
					break
				}
				if i == 50 {
					t.Fatalf("the wrapper's child %d still runs", n)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

// zombie says whether process n has ended and waits for its parent (Linux).
func zombie(n int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", n))
	if err != nil {
		return false
	}
	_, rest, _ := strings.Cut(string(b), ") ")
	return strings.HasPrefix(rest, "Z")
}

// An edit with a syntax error is refused with bash's words, records
// nothing, and the job waits for a better one; without a bash to check
// with, the job says so and the edit runs as it is.
func TestEditChecked(t *testing.T) {
	for _, c := range []struct {
		name    string
		bash    func(*host.Session) string
		checked bool
		code    int
	}{
		{"checked", nil, true, 422},
		{"far bash", func(*host.Session) string { return "" }, false, 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, "echo proposed")
			r.close()
			r.open(Options{Default: true, Bash: c.bash})
			start(t, r)
			p := r.pending()
			if p["checked"] != c.checked {
				t.Errorf("checked: %v", p["checked"])
			}
			code, v := r.decide(p["prompt"], map[string]any{"decision": "edit", "text": "echo edited\nif true; then"})
			if code != c.code {
				t.Fatalf("%d %v", code, v)
			}
			if code == 200 {
				return
			}
			if msg, _ := v["error"].(string); !strings.Contains(msg, "syntax error") || !strings.Contains(msg, "not run") {
				t.Errorf("error %q", msg)
			}
			if _, ok := r.a.Waiting(1); !ok || r.count("approvals") != 0 || r.count("programs") != 0 {
				t.Fatal("a refused edit decided")
			}
			if code, v := r.decide(p["prompt"], map[string]any{"decision": "edit", "text": "echo edited\nif true; then :; fi"}); code != 200 {
				t.Fatalf("the fixed edit: %d %v", code, v)
			}
			r.asked(2)
			if got := r.value("programs.0.text"); got != "echo edited\nif true; then :; fi" {
				t.Errorf("ran %q", got)
			}
		})
	}
}

// The decisions read back in table pages, the latest first, and GET counts
// them.
func TestHistory(t *testing.T) {
	r := newRig(t, "echo one", "echo two", "echo three", "echo four")
	start(t, r)
	for i, d := range []map[string]any{{"decision": "approve"}, {"decision": "reject", "reason": "no"}, {"decision": "edit", "text": "echo 3"}} {
		p := r.pending()
		if code, v := r.decide(p["prompt"], d); code != 200 {
			t.Fatalf("%d: %d %v", i, code, v)
		}
		r.asked(i + 2)
	}
	r.pending()
	if _, v := r.call("GET", "?session=1", nil, false); v["decided"] != 3.0 {
		t.Errorf("decided %v", v["decided"])
	}
	for _, c := range []struct {
		query string
		ids   string
	}{
		{"", "3 2 1"},
		{"&limit=2", "3 2"},
		{"&offset=1&limit=1", "2"},
		{"&offset=2", "1"},
		{"&offset=3", ""},
		{"&offset=-5&limit=1", "3"},
		{"&limit=0", "3 2 1"},
		{"&limit=x", "3 2 1"},
	} {
		code, v := r.call("GET", "decisions?session=1"+c.query, nil, false)
		rows, _ := v["rows"].([]any)
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.(map[string]any)["id"].(string))
		}
		if code != 200 || v["total"] != 3.0 || strings.Join(ids, " ") != c.ids {
			t.Errorf("%q: %d total %v rows %v, want %q", c.query, code, v["total"], ids, c.ids)
		}
	}
	_, v := r.call("GET", "decisions?session=1&limit=2", nil, false)
	row := v["rows"].([]any)
	got := []any{row[0].(map[string]any)["cells"], row[1].(map[string]any)["cells"]}
	for i, want := range []map[string]any{
		{"prompt": 3.0, "program": 2.0, "proposed": "echo three", "decision": "edit", "ran": "echo 3", "reason": ""},
		{"prompt": 2.0, "program": 2.0, "proposed": "echo two", "decision": "reject", "ran": "", "reason": "no"},
	} {
		c := got[i].(map[string]any)
		for k, w := range want {
			if c[k] != w {
				t.Errorf("row %d: %s = %v, want %v", i, k, c[k], w)
			}
		}
		if c["time"].(float64) <= 0 {
			t.Errorf("row %d: no time", i)
		}
	}
	if code, _ := r.call("GET", "decisions?session=2", nil, false); code != 404 {
		t.Errorf("another session: %d", code)
	}
}

// What the record does not show does not run: when the approval can't be
// recorded, the approved program is not run. Here the host has no
// approvals list (approve's module is left out), so the Append fails.
func TestNothingRunsUnrecorded(t *testing.T) {
	dir := t.TempDir()
	r := &rig{t: t, file: filepath.Join(dir, "record.trak"), model: backend.Replies("touch ran", "done")}
	r.a = New(Options{Default: true})
	h, err := host.Open(host.Options{File: r.file, Gate: r.a.Gate,
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: r.model, Runner: shell.Runner(shell.Options{Workdir: dir})}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	r.h = h
	r.srv = httptest.NewServer(http.StripPrefix("/approve/", r.a.Handler(h)))
	t.Cleanup(func() { r.model.Close(); r.close() })
	start(t, r)
	p := r.pending()
	r.decide(p["prompt"], map[string]any{"decision": "approve"})
	if told := r.asked(2); !strings.Contains(told, "not run: can't record approvals") {
		t.Errorf("the model was told %q", told)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("the program ran although its approval was not recorded")
	}
}

// A gate that ends (here, stopped) leaves alone a newer job that waits in
// the same session: only its own entry is taken away.
func TestEndKeepsNewerPending(t *testing.T) {
	r := newRig(t)
	s, err := r.h.Start("one")
	if err != nil {
		t.Fatal(err)
	}
	gate := func(ctx context.Context, text string) chan error {
		end := make(chan error, 1)
		go func() { _, _, err := r.a.Gate(ctx, s, text); end <- err }()
		waitPending(t, r.a, text)
		return end
	}
	ctx1, stop1 := context.WithCancel(context.Background())
	end1 := gate(ctx1, "echo older")
	ctx2, stop2 := context.WithCancel(context.Background())
	defer stop2()
	end2 := gate(ctx2, "echo newer")
	stop1()
	if err := <-end1; err == nil {
		t.Fatal("the stopped gate gave no error")
	}
	if p, ok := r.a.Waiting(1); !ok || p.Text != "echo newer" {
		t.Errorf("after the older gate ended: %+v %v, want the newer one still waiting", p, ok)
	}
	stop2()
	<-end2
	if _, ok := r.a.Waiting(1); ok {
		t.Error("still waiting after both ended")
	}
}

func waitPending(t *testing.T, a *Approve, text string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if p, ok := a.Waiting(1); ok && p.Text == text {
			return
		}
	}
	t.Fatalf("%q does not wait", text)
}
