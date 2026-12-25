package host

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func noSpec(*Session) (Spec, error) { return Spec{}, errors.New("none") }

func word(name string) map[string]func(Call) int {
	return map[string]func(Call) int{name: func(Call) int { return 0 }}
}

// Open refuses a module that takes one of the host's commands, and two
// modules with the same word, with the modules named.
func TestModuleWords(t *testing.T) {
	for _, c := range []struct {
		name string
		mods []Module
		want string // "" opens
	}{
		{"own words", []Module{{Name: "messaging", Commands: word("chat"), Words: []string{"start"}}, {Name: "history", Commands: word("history")}}, ""},
		{"a word both ways in one module", []Module{{Name: "a", Commands: word("x"), Words: []string{"x"}}}, ""},
		{"done", []Module{{Name: "cards", Commands: word("done")}}, `module "cards": the command "done" is the host's`},
		{"done, taken over", []Module{{Name: "messaging", Commands: word("done"), TakesDone: true}}, ""},
		{"done, taken twice", []Module{{Name: "messaging", Commands: word("done"), TakesDone: true}, {Name: "mine", Commands: word("done"), TakesDone: true}}, `modules "messaging" and "mine" both have the command "done"`},
		{"takes done, but kill", []Module{{Name: "m", Commands: word("kill"), TakesDone: true}}, `module "m": the command "kill" is the host's`},
		{"post", []Module{{Name: "cards", Commands: word("post")}}, `module "cards": the command "post" is the host's`},
		{"a word that is the host's", []Module{{Name: "w", Words: []string{"kill"}}}, `module "w": the command "kill" is the host's`},
		{"two with chat", []Module{{Name: "messaging", Commands: word("chat")}, {Name: "mine", Commands: word("chat")}}, `modules "messaging" and "mine" both have the command "chat"`},
		{"a word and a command", []Module{{Name: "messaging", Words: []string{"start"}}, {Name: "mine", Commands: word("start")}}, `modules "messaging" and "mine" both have the command "start"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, err := Open(Options{File: filepath.Join(t.TempDir(), "r.trak"), Modules: c.mods, Spec: noSpec})
			if err == nil {
				h.Close()
			}
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("got %v, want %q", err, c.want)
			}
		})
	}
}

// A mistake in a module's schema names the module and the part, and quotes
// the line, with the syntax.
func TestModuleSchemaMistake(t *testing.T) {
	good := Module{Name: "good", Session: "  notes2: list(text),\n"}
	for _, c := range []struct {
		name string
		mod  Module
		want []string
	}{
		{"a bracket in Session", Module{Name: "cards", Session: "  cards: list(card),\n  more: [card],\n", Types: "object card {\n  title: str,\n}\n"},
			[]string{`module "cards": its Session:`, "at line 2, column", `"  more: [card],"`, `"  cards: list(card),\n"`}},
		{"a bracket in Types", Module{Name: "cards", Session: "  cards: list(card),\n", Types: "object card {\n  title: [str],\n}\n"},
			[]string{`module "cards": its Types:`, "at line 2,", `"  title: [str],"`, "object card {"}},
		{"in Root", Module{Name: "roots", Root: "  x: list(str) = ,\n"},
			[]string{`module "roots": its Root:`, "at line 1,", `"  x: list(str) = ,"`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Open(Options{File: filepath.Join(t.TempDir(), "r.trak"), Modules: []Module{good, c.mod}, Spec: noSpec})
			if err == nil {
				t.Fatal("opened")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("%v\nwants %q", err, w)
				}
			}
		})
	}
}

// A record made with a module can't be opened without it, and the error says
// so in words a person can act on.
func TestDroppedModule(t *testing.T) {
	mods := []Module{
		{Name: "messaging", Session: "  messages: list(msg),\n", Root: "  people: list(str),\n", Types: "object msg {\n  text: text,\n  from: str,\n}\n"},
	}
	for _, c := range []struct {
		name string
		mods []Module
		want string
	}{
		{"none", nil, "this record was made with a module that adds sessions.messages, which is not in Options.Modules; add it, or use a new file"},
		{"its root field gone", []Module{{Name: "messaging", Session: mods[0].Session, Types: mods[0].Types}}, "a module that adds people, which is not in Options.Modules"},
		{"a field of its type gone", []Module{{Name: "messaging", Session: mods[0].Session, Root: mods[0].Root, Types: "object msg {\n  text: text,\n}\n"}},
			"a module whose schema has sessions.messages.from, which no module in Options.Modules has now"},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "r.trak")
			h, err := Open(Options{File: file, Modules: mods, Spec: noSpec})
			if err != nil {
				t.Fatal(err)
			}
			h.Close()
			_, err = Open(Options{File: file, Modules: c.mods, Spec: noSpec})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v\nwant %q", err, c.want)
			}
			if h, err := Open(Options{File: file, Modules: mods, Spec: noSpec}); err != nil {
				t.Errorf("with the module again: %v", err)
			} else {
				h.Close()
			}
		})
	}
}

// What the model is told of a program's end.
func TestResult(t *testing.T) {
	for _, c := range []struct {
		name, kind, how, file, tail string
		size                        int64
		want                        string
	}{
		{"empty", "job", "exit code 0", "/o/1", "", 0, "Program 1 ended after 2 s, exit code 0. Its output is empty."},
		{"whole", "job", "exit code 1", "/o/1", "a\nb\n", 4, "Program 1 ended after 2 s, exit code 1. Its output:\n  a\n  b"},
		{"longer", "job", "exit code 0", "/o/1", "b\n", 4, "Program 1 ended after 2 s, exit code 0. Its output is 4 bytes, all of it in /o/1. The end:\n  b"},
		{"watchdog", "watchdog", "exit code 0", "/o/2", "", 0, "Watchdog program 1 ended after 2 s, exit code 0. Its output is empty."},
		{"monitor", "monitor", "exit code 0", "/o/3", "x\n", 9, "The end of the running program's output so far:\n  x"},
		{"lost, unread", "job", "lost: the host stopped while it ran", "/o/1", "", 0,
			"Program 1 ended after 2 s, lost: the host stopped while it ran. What it wrote before that is in /o/1."},
		{"lost, read whole", "job", "lost: the host stopped while it ran", "/o/1", "1\n2\n", 4,
			"Program 1 ended after 2 s, lost: the host stopped while it ran. What it wrote before that is in /o/1. It is:\n  1\n  2"},
		{"lost, read its end", "job", "lost: the host stopped while it ran", "/o/1", "2\n", 4,
			"Program 1 ended after 2 s, lost: the host stopped while it ran. What it wrote before that is in /o/1. It is 4 bytes. The end:\n  2"},
		{"lost before it started", "job", "lost: the runner did not answer within 3m0s", "", "", 0,
			"Program 1 ended after 2 s, lost: the runner did not answer within 3m0s. Its output is empty."},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := result(c.kind, 1, c.how, 2, c.file, c.tail, c.size); got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}
