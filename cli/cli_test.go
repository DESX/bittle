package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/guard"
	"github.com/desx/bittle/history"
	"github.com/desx/bittle/host"
	"github.com/desx/bittle/messaging"
	"github.com/desx/bittle/shell"
	"github.com/desx/bittle/web"
	trak "github.com/desx/trak/go"
)

// server runs the real web, history and guard over a host whose model
// answers every message with a start call and done. It returns the token
// file.
func server(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	f := backend.NewFake()
	f.More = func(r host.Request) backend.Step {
		last := r.Messages[len(r.Messages)-1].Text
		switch {
		case r.Kind == "watchdog":
			return backend.Step{Text: "bittle ok"}
		case strings.Contains(last, "user:"):
			return backend.Step{Text: "bittle start 1 \"hello from the agent\"\necho working\nbittle done"}
		}
		return backend.Step{Text: "bittle done"}
	}
	var h *host.Host
	h, err := host.Open(host.Options{
		File: filepath.Join(dir, "sessions.trak"),
		Modules: []host.Module{web.Module(), messaging.Module(),
			history.Module(history.Options{File: func() *trak.File { return h.File().File }})},
		Spec: func(*host.Session) (host.Spec, error) {
			return host.Spec{Model: f, Runner: shell.Runner(shell.Options{Workdir: dir})}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	w := web.New(h, web.Options{})
	mux := http.NewServeMux()
	mux.Handle("/api/", http.StripPrefix("/api", w))
	mux.Handle("/api/history", history.Handler(h.File().File))
	srv := httptest.NewUnstartedServer(nil)
	tokens := filepath.Join(dir, "data.token")
	g, err := guard.New(guard.Options{Addr: srv.Listener.Addr().String(), File: tokens})
	if err != nil {
		t.Fatal(err)
	}
	srv.Config.Handler = g.Wrap(mux)
	srv.Start()
	t.Cleanup(func() { srv.Close(); w.Close(); h.Close() })
	return tokens
}

// cli runs one command and returns its exit code and output.
func cli(t *testing.T, file, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Run(context.Background(), Options{File: file}, args, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

// eventually runs a command until its output holds want.
func eventually(t *testing.T, file, want string, args ...string) string {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		_, out, _ := cli(t, file, "", args...)
		if strings.Contains(out, want) {
			return out
		}
		if time.Now().After(end) {
			t.Fatalf("%v: no %q in %q", args, want, out)
		}
	}
}

func TestCommands(t *testing.T) {
	file := server(t)
	if code, out, errOut := cli(t, file, "", "start", "first", "hello", "there"); code != 0 || out != "1\n" {
		t.Fatalf("start: %d %q %q", code, out, errOut)
	}
	if code, out, _ := cli(t, file, "", "list"); code != 0 || !strings.HasPrefix(out, "1 ") || !strings.Contains(out, "first") {
		t.Errorf("list: %d %q", code, out)
	}
	eventually(t, file, "agent hello from the agent", "show", "1", "--kind", "agent")
	if code, _, errOut := cli(t, file, "second line\nand third\n", "send", "1", "-"); code != 0 {
		t.Fatalf("send -: %d %q", code, errOut)
	}
	out := eventually(t, file, "user second line⏎and third", "show", "1", "--kind=user")
	if !strings.Contains(out, " user hello there\n") || strings.Count(out, "\n") != 2 {
		t.Errorf("show --kind user: %q", out)
	}
	if out := eventually(t, file, "=== ", "show", "1", "--full", "--kind", "user", "--grep", "THIRD"); !strings.Contains(out, "second line\nand third\n") {
		t.Errorf("show --full: %q", out)
	}
	if out := eventually(t, file, "script #2", "show", "1", "--last", "1"); strings.Contains(out, "hello there") {
		t.Errorf("show --last 1, all kinds: %q", out)
	}
	if code, out, _ := cli(t, file, "", "show", "1", "--grep", "nowhere"); code != 1 || out != "" {
		t.Errorf("show of nothing: %d %q", code, out)
	}
	if code, _, _ := cli(t, file, "", "stop", "1"); code != 0 {
		t.Errorf("stop: %d", code)
	}
	if code, out, _ := cli(t, file, "", "link"); code != 0 || !strings.Contains(out, guard.LoginPath+"?code=") {
		t.Errorf("link: %d %q", code, out)
	} else if r, err := http.Get(strings.TrimSpace(out)); err != nil || r.StatusCode != 200 || len(r.Cookies()) != 1 {
		t.Errorf("the link does not log in: %v %v", err, r)
	}

	// Not found and refused: 1, with the server's words.
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"send", "9", "hi"}, `no session "9"`},
		{[]string{"stop", "9"}, `no session "9"`},
		{[]string{"show", "9"}, "no such session"},
		{[]string{"follow", "9"}, "no such session"},
		{[]string{"show", "1", "--kind", "notes"}, `unknown kind "notes"`},
	} {
		if code, _, errOut := cli(t, file, "", c.args...); code != 1 || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: %d %q, want 1 and %q", c.args, code, errOut, c.want)
		}
	}
	// Usage: 2, and nothing is sent.
	for _, args := range [][]string{{}, {"bogus"}, {"send", "1"}, {"send", "1", "-"}, {"show", "x"}, {"stop", "0"},
		{"list", "--nope"}, {"stop", "1", "2"}, {"show", "1", "--kind"}, {"list", "--all=yes"}, {"link", "now"}} {
		if code, _, errOut := cli(t, file, "", args...); code != 2 || !strings.Contains(errOut, "usage:") {
			t.Errorf("%v: %d %q, want 2", args, code, errOut)
		}
	}
}

func TestTokenFile(t *testing.T) {
	file := server(t)
	addr, _, err := guard.ReadTokenFile(file)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		os.Chmod(p, mode)
		return p
	}
	for _, c := range []struct {
		file, want string
	}{
		{filepath.Join(dir, "none"), "no server to talk to"},
		{write("open", addr+"\n"+strings.Repeat("a", 32)+"\n", 0o644), "not a private file"},
		{write("wrong", addr+"\n"+strings.Repeat("a", 32)+"\n", 0o600), "wrong token (401)"},
		{write("short", addr+"\n", 0o600), "want two lines"},
	} {
		if code, _, errOut := cli(t, c.file, "", "list"); code != 1 || !strings.Contains(errOut, c.want) {
			t.Errorf("%s: %d %q, want 1 and %q", filepath.Base(c.file), code, errOut, c.want)
		}
	}
	link := filepath.Join(dir, "link")
	os.Symlink(file, link)
	if code, _, errOut := cli(t, link, "", "list"); code != 1 {
		t.Errorf("a link to the token file: %d %q", code, errOut)
	}
}

// syncBuffer is written by follow while the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestFollow(t *testing.T) {
	file := server(t)
	if code, _, errOut := cli(t, file, "", "start", "f", "before"); code != 0 {
		t.Fatal(errOut)
	}
	eventually(t, file, "agent hello", "show", "1", "--kind", "agent")
	ctx, cancel := context.WithCancel(context.Background())
	var out, errOut syncBuffer
	ended := make(chan int)
	go func() { ended <- Run(ctx, Options{File: file}, []string{"follow", "1"}, nil, &out, &errOut) }()
	time.Sleep(200 * time.Millisecond) // follow has read where the session is
	cli(t, file, "", "send", "1", "now\nthen")
	for end := time.Now().Add(10 * time.Second); !strings.Contains(out.String(), "agent hello from the agent"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("follow: %q %q", out.String(), errOut.String())
		}
	}
	cancel()
	select {
	case code := <-ended:
		got := out.String()
		if code != 0 || strings.Contains(got, "before") || !strings.HasPrefix(got, "2 ") || !strings.Contains(got, " user now⏎then\n") {
			t.Errorf("follow: %d %q %q", code, got, errOut.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("follow did not end when cancelled")
	}
}
