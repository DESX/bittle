package history

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

// counting is n bytes of distinct lines, so a cut or a seam shows.
func counting(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "line %05d\n", i)
	}
	return b.String()[:n]
}

var long3000, long5000 = counting(3000), counting(5000)

// small writes one session of every kind of item: two messages of the user
// and a post before a compaction, a job and a watchdog program, a refused
// reply, outputs cut and whole, and a message no prompt has told yet.
func small(t *testing.T, messages bool) *trak.File {
	path := filepath.Join(t.TempDir(), "small.trak")
	var modules []host.Module
	if messages {
		modules = append(modules, messagingSchema)
	}
	g := newGen(t, path, modules...)
	s := g.start("small", messages)
	s.user("hello\nsecond line") // turn 1
	s.prompt("operational", "user: hello")
	s.reply("run", "bittle start 1 \"hi\"\necho hi")
	if messages {
		s.add("messages", "hi there")
	}
	s.program("job", "echo hi", "hi\n")
	s.prompt("watchdog", "Watchdog turn") // 2
	s.reply("run", "bittle ok")
	s.program("watchdog", "bittle ok", "")
	s.prompt("compaction", "the context is full") // 3
	s.reply("notes", "the user said hello\nnotes line")
	s.user("Second MESSAGE") // turn 4
	s.add("inbox", map[string]any{"source": "program 1", "text": "background done"})
	s.prompt("operational", "user: Second MESSAGE") // 4
	s.reply("refused", "echo no start")
	s.prompt("operational", "Your last reply was not run") // 5
	s.reply("run", "seq 3000")
	s.program("job", "seq 3000", long3000)
	s.prompt("operational", "Program 3 ended") // 6
	s.reply("run", "seq 5000")
	s.program("job", "seq 5000", long5000)
	s.user("pending") // turn 7: no prompt has told it yet
	f, err := trak.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func history(t *testing.T, f *trak.File, args ...string) (string, int) {
	t.Helper()
	var b bytes.Buffer
	code := run(Options{File: func() *trak.File { return f }}, 1, args, &b)
	return b.String(), code
}

func TestKinds(t *testing.T) {
	f := small(t, true)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"user"}, `1 2026-12-24T08:00:00Z user hello⏎second line
4 2026-12-24T08:00:02Z user Second MESSAGE
7 2026-12-24T08:00:04Z user pending
`},
		{[]string{"agent"}, "1 2026-12-24T08:00:00Z agent hi there\n"},
		{[]string{"scripts"}, `1 2026-12-24T08:00:00Z script #1 echo hi
5 2026-12-24T08:00:03Z script #3 seq 3000
6 2026-12-24T08:00:04Z script #4 seq 5000
`},
		{[]string{"watchdog"}, "2 2026-12-24T08:00:01Z watchdog #2 bittle ok\n"},
		{[]string{"compactions"}, "3 2026-12-24T08:00:02Z compaction the user said hello⏎notes line\n"},
		{[]string{"outputs", "--range", "1:2"}, `1 2026-12-24T08:00:01Z output #1 exit code 0, 3 bytes, all in /tmp/bittle/sessions.0/1.out:⏎hi
2 2026-12-24T08:00:01Z output #2 exit code 0, no output
`},
		{[]string{"all", "--range", "3:4"}, `3 2026-12-24T08:00:02Z compaction the user said hello⏎notes line
4 2026-12-24T08:00:02Z user Second MESSAGE
4 2026-12-24T08:00:02Z post program 1: background done
`},
		// A refused reply shows in all, though messaging is on.
		{[]string{"all", "--range", "4:4"}, `4 2026-12-24T08:00:02Z user Second MESSAGE
4 2026-12-24T08:00:02Z post program 1: background done
4 2026-12-24T08:00:03Z refused echo no start
`},
		{[]string{"all", "--last", "1"}, `6 2026-12-24T08:00:04Z script #4 seq 5000
6 2026-12-24T08:00:04Z output #4 exit code 0, 5000 bytes, all in /tmp/bittle/sessions.0/4.out:⏎line 00000⏎line 00001⏎`},
		{[]string{"user", "--grep", "second"}, `1 2026-12-24T08:00:00Z user hello⏎second line
4 2026-12-24T08:00:02Z user Second MESSAGE
`},
		{[]string{"user", "--range", "2:"}, "4 2026-12-24T08:00:02Z user Second MESSAGE\n7 2026-12-24T08:00:04Z user pending\n"},
		{[]string{"user", "--range", ":4"}, "1 2026-12-24T08:00:00Z user hello⏎second line\n4 2026-12-24T08:00:02Z user Second MESSAGE\n"},
		{[]string{"user", "--full", "--last=3"}, "=== 4 2026-12-24T08:00:02Z user\nSecond MESSAGE\n=== 7 2026-12-24T08:00:04Z user\npending\n"},
	} {
		got, code := history(t, f, c.args...)
		if !strings.HasPrefix(got, c.want) || code != 0 {
			t.Errorf("history %s: %d\n%s\nwant\n%s", strings.Join(c.args, " "), code, got, c.want)
		}
	}
}

func TestOutputs(t *testing.T) {
	f := small(t, true)
	got, _ := history(t, f, "outputs", "--full", "--range", "5:6")
	parts := strings.Split(got, "=== ")
	if len(parts) != 3 {
		t.Fatalf("%q", got)
	}
	// Head and tail overlap: the whole output, once.
	if want := "#3 exit code 0, 3000 bytes, all in /tmp/bittle/sessions.0/3.out:\n" + long3000; !strings.HasSuffix(strings.TrimSuffix(parts[1], "\n"), want) {
		t.Errorf("3000 bytes:\n%.300s", parts[1])
	}
	// They don't: what is left out is said.
	want := long5000[:2000] + "\n[... 1000 bytes left out ...]\n" + long5000[3000:]
	if !strings.HasSuffix(strings.TrimSuffix(parts[2], "\n"), want) {
		t.Errorf("5000 bytes:\n%.300s", parts[2])
	}
	// One line: cut, and said so.
	line, _ := history(t, f, "outputs", "--range", "6:6")
	if !strings.HasSuffix(line, " bytes more: --full shows all)\n") || strings.Count(line, "\n") != 1 {
		t.Errorf("%q", line)
	}
}

// Without messaging, the agent's messages are its replies; in all, only
// those that did not run show, since the others are scripts, and a refused
// one is refused, as with messaging.
func TestNoMessaging(t *testing.T) {
	f := small(t, false)
	got, _ := history(t, f, "agent")
	if strings.Count(got, "\n") != 5 || !strings.Contains(got, "4 2026-12-24T08:00:02Z agent echo no start") {
		t.Errorf("%s", got)
	}
	got, _ = history(t, f, "all")
	if strings.Count(got, " agent ") != 0 || !strings.Contains(got, "\n4 2026-12-24T08:00:02Z refused echo no start\n") {
		t.Errorf("%s", got)
	}
}

func TestErrors(t *testing.T) {
	f := small(t, true)
	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{nil, 2, "history: which kind?\nusage: history KIND"},
		{[]string{"users"}, 2, `history: unknown kind "users"`},
		{[]string{"user", "--last"}, 2, `history: "" is not a number of turns`},
		{[]string{"user", "--range", "3"}, 2, "history: --range wants A:B"},
		{[]string{"user", "--loud"}, 2, `history: unknown flag "--loud"`},
		{[]string{"user", "--grep", "nobody said this"}, 1, ""},
		{[]string{"user", "--session", "2"}, 1, "history: this program may read only its own session's history\n"},
	} {
		got, code := history(t, f, c.args...)
		if code != c.code || !strings.HasPrefix(got, c.want) || (c.want == "" && got != "") {
			t.Errorf("history %v: %d %q", c.args, code, got)
		}
	}
	var b bytes.Buffer
	if code := run(Options{File: func() *trak.File { return f }, Others: true}, 1, []string{"user", "--session", "2"}, &b); code != 1 || b.String() != "history: no such session: 2\n" {
		t.Errorf("%d %q", code, b.String())
	}
}
