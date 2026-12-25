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
		{"ansi-c", "bittle start 3 $'Two\\nlines, \\'quoted\\''\n", 0, "", false, "double quotes"},
		{"escaped quote", `bittle start 1 "Say \"hi\" and \$5"`, 1, `Say "hi" and $5`, false, ""},
		{"bare words", "bittle start 4 Building the whole tree; make -j8", 4, "Building the whole tree", false, ""},
		{"joined words", `bittle start 1 Don"'"t 'stop' now # a comment`, 1, "Don't stop now", false, ""},
		{"substitution", `bittle start 1 "Files: $(ls | wc -l)"`, 0, "", false, "shown as written"},
		{"quote over lines", "bittle start 1 \"First line\nsecond line\"\nls", 1, "First line\nsecond line", false, ""},
		{"continued line", "bittle start 1 Looking \\\n  around\nls", 1, "Looking around", false, ""},
		{"and then", `bittle start 2 "Testing" && go test ./...`, 2, "Testing", false, ""},
		{"blank lines and shebang", "\n\n#!/bin/bash\n# look first\n  bittle start 1 \"Looking\"\nls", 1, "Looking", false, ""},
		{"crlf after a backslash", "bittle start 1 \\\r\n0", 0, "", false, "no message"},
		{"crlf", "bittle start 1 \"Looking\"\r\nls\r\n", 1, "Looking", false, ""},
		{"done only", `bittle done "There are 3 files."`, 0, "", true, ""},
		{"done only, no text", "bittle done\n", 0, "", true, ""},
		{"done with substitution", `bittle done There are $(ls | wc -l) files`, 0, "", false, "no $(...), backticks"},
		{"blocked only", "# no more\nbittle blocked 'Which branch?';\n\n", 0, "", true, ""},
		{"done from a heredoc", "bittle done - <<'END'\nTwo\nlines\nEND\n", 0, "", true, ""},
		{"done from a heredoc, then more", "bittle done - <<END\nTwo\nEND\nls", 0, "", false, "no other command"},
		{"done and more", "bittle done ok\nls", 0, "", false, "no other command"},
		{"done in a pipe", "bittle done ok | tee x", 0, "", false, "no other command"},
		// From a hostile review: a done-only reply runs nothing else.
		{"heredoc, then a command on its line", "bittle done - <<EOF; a\nresult\nEOF", 0, "", false, "no other command"},
		{"heredoc, then ; on its line", "bittle done x <<EOF ; b\nEOF", 0, "", false, "no other command"},
		{"done with a quoted substitution", `bittle done "$(a)"`, 0, "", false, "no $(...), backticks"},
		{"done with backticks", "bittle done `a`", 0, "", false, "no $(...), backticks"},
		{"done with a redirection", "bittle done x > f", 0, "", false, "no redirection"},
		{"done, heredoc that expands", "bittle done - <<EOF\n$(a)\nEOF", 0, "", false, "no $(...)"},
		{"done, quoted heredoc may hold $(", "bittle done - <<'EOF'\n$(a)\nEOF", 0, "", true, ""},
		{"done, heredoc word with a space", "bittle done - <<'E O'\nE O\n", 0, "", true, ""},
		{"done, heredoc, then a command", "bittle done <<EOF\nEOF\na", 0, "", false, "no other command"},
		{"done, two heredocs", "bittle done x <<EOF <<FOO\nEOF\na\nFOO", 0, "", true, ""},
		{"done, <<- drops tabs", "bittle done - <<-EOF\n\tx\n\tEOF\n", 0, "", true, ""},
		{"done, << keeps tabs", "bittle done - <<EOF\n\tEOF\na", 0, "", false, "no other command"},
		{"done, substitution over a joined line", "bittle done \"$\\\n(a)\"", 0, "", false, "backticks"},
		{"done, heredoc body over a joined line", "bittle done - <<E\nx\\\nE\n# $(a)", 0, "", false, "no other command"},
		{"done, heredoc with ${...}", "bittle done - <<E\n${x:?}\nE", 0, "", false, "no other command"},
		{"done with ${...}", "bittle done ${x:?}", 0, "", false, "backticks"},
		{"done, heredoc on another descriptor", "bittle done 1027<<'E O'\nE O", 0, "", false, "no redirection"},
		{"done with a subshell", "bittle done (a)", 0, "", false, "no other command"},
		// The start call as bash reads it.
		{"start, redirection", "bittle start 1 \"msg\" >x; a", 0, "", false, "redirection"},
		{"start, 2>", "bittle start 1 msg 2>/dev/null", 0, "", false, "redirection"},
		{"start, &>", "bittle start 1 msg &>/dev/null", 0, "", false, "redirection"},
		{"start, process substitution", "bittle start 1 x > >(a)", 0, "", false, "redirection"},
		{"start, <(", "bittle start 1 x <(a)", 0, "", false, "redirection"},
		{"start, heredoc", "bittle start 1 x <<EOF\nEOF", 0, "", false, "redirection"},
		{"start, a lone paren", "bittle start 1 msg)", 0, "", false, "( or )"},
		{"start, quoted parens", "bittle start 1 'a (b)' \"c)\"", 1, "a (b) c)", false, ""},
		// What $(...) and its kin hold is not read: bash may run or fail on it.
		{"start, substitution with a quoted paren", `bittle start 1 $(echo ")")`, 0, "", false, "shown as written"},
		{"start, nested substitution", `bittle start 1 "a $(echo "$(b)")"`, 0, "", false, "shown as written"},
		{"start, case pattern in a substitution", "bittle start 1 $(case x in x) a;; esac) > f", 0, "", false, "shown as written"},
		{"start, arithmetic", "bittle start 1 'Step' $((1+2)) of 3", 0, "", false, "shown as written"},
		{"start, old arithmetic", "bittle start 1 Step $[1+2]", 0, "", false, "shown as written"},
		{"start, backticks", "bittle start 1 \"Files: `ls`\"", 0, "", false, "shown as written"},
		{"start, substitution over a joined line", "bittle start 1 \"x $\\\n(a)\"", 0, "", false, "shown as written"},
		{"start, escaped dollar", `bittle start 1 "costs \$(5)"`, 1, "costs $(5)", false, ""},
		{"start, $ alone", `bittle start 1 "5 $ each" $`, 1, "5 $ each $", false, ""},
		{"start, ansi-c quote", `bittle start 1 $'it\'s'`, 0, "", false, "double quotes"},
		{"start, ansi-c quote never closed", `bittle start 1 $'it\'`, 0, "", false, "never closed"},
		{"done, ansi-c quote", `bittle done $'it\'s'`, 0, "", true, ""},
		{"start, escape characters dropped", `bittle start 1 "a` + "\x1b" + `[2Khidden"`, 1, "a[2Khidden", false, ""},
		{"start, then or", "bittle start 1 x || a", 1, "x", false, ""},
		{"start, comment", "bittle start 1 x # c\na", 1, "x", false, ""},
		{"start, # in a word", "bittle start 1 x#y", 1, "x#y", false, ""},
		{"start, a tab", "bittle\tstart 1 x", 1, "x", false, ""},
		{"start, joined word", "bittle st\\\nart 1 x", 1, "x", false, ""},
		{"start, expansions as written", "bittle start 1 ~ {a,b} a* $x", 1, "~ {a,b} a* $x", false, ""},
		{"start, ${...}", "bittle start 1 ${x}", 0, "", false, "${...}"},
		{"start, ${...} in quotes", `bittle start 1 "a ${x:-y}"`, 0, "", false, "${...}"},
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
