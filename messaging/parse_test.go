package messaging

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		name, reply string
		level       int
		text        string
		only        bool
		problem     string // a part of the problem; "" lets it run
	}{
		{"double quotes", "bittle start 1 \"Looking at the files\"\nls", 1, "Looking at the files", false, ""},
		{"single quotes", "bittle start 2 'It'\\''s building'\nmake", 2, "It's building", false, ""},
		{"ansi-c", "bittle start 3 $'Two\\nlines, \\'quoted\\''\n", 3, "Two\nlines, 'quoted'", false, ""},
		{"escaped quote", `bittle start 1 "Say \"hi\" and \$5"`, 1, `Say "hi" and $5`, false, ""},
		{"bare words", "bittle start 4 Building the whole tree; make -j8", 4, "Building the whole tree", false, ""},
		{"joined words", `bittle start 1 Don"'"t 'stop' now # a comment`, 1, "Don't stop now", false, ""},
		{"substitution kept", `bittle start 1 "Files: $(ls | wc -l)"`, 1, "Files: $(ls | wc -l)", false, ""},
		{"quote over lines", "bittle start 1 \"First line\nsecond line\"\nls", 1, "First line\nsecond line", false, ""},
		{"continued line", "bittle start 1 Looking \\\n  around\nls", 1, "Looking around", false, ""},
		{"and then", `bittle start 2 "Testing" && go test ./...`, 2, "Testing", false, ""},
		{"blank lines and shebang", "\n\n#!/bin/bash\n# look first\n  bittle start 1 \"Looking\"\nls", 1, "Looking", false, ""},
		{"crlf", "bittle start 1 \"Looking\"\r\nls\r\n", 1, "Looking", false, ""},
		{"done only", `bittle done "There are 3 files."`, 0, "", true, ""},
		{"done only, no text", "bittle done\n", 0, "", true, ""},
		{"done with substitution", `bittle done There are $(ls | wc -l) files`, 0, "", true, ""},
		{"blocked only", "# no more\nbittle blocked 'Which branch?';\n\n", 0, "", true, ""},
		{"done from a heredoc", "bittle done - <<'END'\nTwo\nlines\nEND\n", 0, "", true, ""},
		{"done from a heredoc, then more", "bittle done - <<END\nTwo\nEND\nls", 0, "", false, "must open with the start call"},
		{"done and more", "bittle done ok\nls", 0, "", false, "must open with the start call"},
		{"done in a pipe", "bittle done ok | tee x", 0, "", false, "must open with the start call"},
		{"no start call", "ls -la", 0, "", false, `bittle start 1 "Looking at the build files"`},
		{"empty", "\n\n", 0, "", false, "must open with the start call"},
		{"start later", "cd src\nbittle start 1 \"Looking\"\nls", 0, "", false, "yours is on line 2"},
		{"another prefix", `sophie start 1 "Looking"`, 0, "", false, "must open with the start call"},
		{"startup is not start", "bittle startup 1 x", 0, "", false, "must open with the start call"},
		{"no level", `bittle start "Looking"`, 0, "", false, "LEVEL must be 1, 2, 3 or 4"},
		{"level too high", `bittle start 5 "Looking"`, 0, "", false, "LEVEL must be 1, 2, 3 or 4"},
		{"level zero", `bittle start 0 "Looking"`, 0, "", false, "LEVEL must be 1, 2, 3 or 4"},
		{"nothing after start", "bittle start\nls", 0, "", false, "needs LEVEL, 1 to 4, and a message"},
		{"no message", "bittle start 2\nls", 0, "", false, "no message for the user"},
		{"empty message", `bittle start 2 ""`, 0, "", false, "no message for the user"},
		{"open quote", "bittle start 1 \"Looking\nls", 0, "", false, "never closed"},
		{"apostrophe", "bittle start 1 Don't stop\nls", 0, "", false, "never closed"},
		{"fence", "```bash\nbittle start 1 \"Looking\"\nls\n```", 0, "", false, "code fence"},
	}
	for _, c := range cases {
		st, problem := parse(c.reply, "bittle")
		if c.problem == "" {
			if problem != "" || st.level != c.level || st.text != c.text || st.only != c.only {
				t.Errorf("%s: got %+v, %q", c.name, st, problem)
			}
		} else if !strings.Contains(problem, c.problem) {
			t.Errorf("%s: the problem is %q, not about %q", c.name, problem, c.problem)
		}
	}
}

// Every problem says how to fix the reply: it shows a start call to copy.
func TestProblemsShowTheFix(t *testing.T) {
	for _, reply := range []string{"ls", `bt start 9 "x"`, "bt start 1", "```\nls\n```", "bt start 1 'x", "bt start 1 \"\""} {
		if _, problem := parse(reply, "bt"); !strings.Contains(problem, `bt start 1 "Looking at the build files"`) {
			t.Errorf("%q: %q", reply, problem)
		}
	}
}
