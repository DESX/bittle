package messaging

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// start is what a reply's first command says.
type start struct {
	level int    // 1 to 4
	text  string // the message
	only  bool   // the reply is only a done or blocked call: no start call needed
}

// parse reads the start call from a reply, or says how to fix a reply
// without one. Blank lines and comment lines, a shebang among them, may come
// before it: bash ignores them too.
func parse(reply, p string) (st start, problem string) {
	lines := strings.Split(reply, "\n") // a \r stays, as bash keeps it
	i := 0
	for i < len(lines) && (strings.TrimSpace(lines[i]) == "" || strings.HasPrefix(strings.TrimSpace(lines[i]), "#")) {
		i++
	}
	example := fmt.Sprintf(`%s start 1 "Looking at the build files"`, p)
	none := fmt.Sprintf(`Every reply must open with the start call on its first line: %s start LEVEL "message", with LEVEL 1 to 4 for how long the program may take and a one-line message for the user. Send the program again with a first line such as: %s. Only a reply that is just %s done TEXT or %s blocked TEXT needs none.`, p, example, p, p)
	if i == len(lines) {
		return st, none
	}
	first := strings.TrimSpace(lines[i])
	if strings.HasPrefix(first, "```") {
		return st, "Your reply is in a code fence. Send the program alone, without ```, its first line the start call, such as: " + example
	}
	c := command(strings.Join(lines[i:], "\n"))
	if len(c.words) >= 2 && c.words[0] == p && (c.words[1] == "done" || c.words[1] == "blocked") {
		if c.only() {
			return start{only: true}, ""
		}
		return st, fmt.Sprintf(`A reply without the start call may be only %s done TEXT or %s blocked TEXT, with a plain TEXT or a heredoc: no $(...), backticks or ${...}, no redirection, and no other command. Yours runs more, so open it with the start call, such as: %s`, p, p, example)
	}
	if len(c.words) < 2 || c.words[0] != p || c.words[1] != "start" {
		for j := i + 1; j < len(lines); j++ {
			if f := strings.Fields(lines[j]); len(f) > 1 && f[0] == p && f[1] == "start" {
				return st, fmt.Sprintf("The start call must be the first line of the reply, but yours is on line %d. Move it to the top, before every other command.", j+1)
			}
		}
		return st, none
	}
	switch {
	case c.expand:
		return st, "Your start call has $(...), backticks, ${...} or $[...]. Its message is shown as written, before the program runs, so the user would read them as they are. Write it plainly and tell results with chat or done, such as: " + example
	case !c.closed:
		return st, "A quote in your start call is never closed, so bash would read the rest of the reply as its message. Close it, such as: " + example
	case c.redirect || len(c.heredocs) > 0:
		return st, "Your start call has a redirection (<, >, a heredoc, or <(...)), which bash would act on. Quote the message instead, such as: " + example
	case c.ansi:
		return st, "Your start call has a $'...' quote. Write the message in double quotes, such as: " + example
	case c.paren:
		return st, "Your start call has a ( or ) outside quotes, which bash fails on. Quote the message, such as: " + example
	}
	if len(c.words) < 3 {
		return st, fmt.Sprintf(`The start call needs LEVEL, 1 to 4, and a message, such as: %s. Yours is: %s`, example, first)
	}
	n, err := strconv.Atoi(c.words[2])
	if err != nil || n < 1 || n > 4 {
		return st, fmt.Sprintf(`The start call's LEVEL must be 1, 2, 3 or 4, right after "%s start", then the message, such as: %s. Yours is: %s`, p, example, first)
	}
	st.level = n
	st.text = strings.TrimSpace(clean(strings.Join(c.words[3:], " ")))
	if st.text == "" {
		return st, fmt.Sprintf(`The start call has no message for the user. Write one after LEVEL, such as: %s. Yours is: %s`, example, first)
	}
	return st, ""
}

// clean drops control characters but newlines and tabs, such as an escape
// that would move a terminal's cursor, and bytes that are not UTF-8.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// heredoc is a << operator of a command.
type heredoc struct {
	end    string // the line that ends its body
	quoted bool   // its word was quoted: the body is not expanded
	tabs   bool   // <<-: leading tabs are dropped
}

// cmd is the first command of a source, as bash reads it.
type cmd struct {
	words    []string // without its heredoc operators
	rest     string   // what follows its separator
	sep      byte     // '\n', ';', '&' or '|'; 0 at the end
	closed   bool     // every quote is closed
	redirect bool     // a <, >, &> or |& outside quotes, but a heredoc
	paren    bool     // a ( or ) outside quotes and substitutions
	expand   bool     // a $(...), `...`, ${...} or $[...], quoted or not: the reader stops there
	ansi     bool     // a $'...'
	heredocs []heredoc
}

// only is whether c alone is a whole reply that runs nothing but itself: a
// done or blocked call with plain words, or heredocs whose bodies come on
// the lines after it and expand nothing, and then only blank lines and
// comments.
func (c cmd) only() bool {
	if !c.closed || c.paren || c.expand || c.redirect {
		return false
	}
	rest := c.rest
	switch {
	case len(c.heredocs) > 0 && c.sep != '\n' && c.sep != 0:
		return false // the body starts after the line: ;b would run
	case c.sep != '\n' && c.sep != ';' && c.sep != 0:
		return false
	}
	for _, h := range c.heredocs {
		if !h.quoted && strings.Contains(rest, "\\\n") {
			return false // bash joins the lines of the body: not read here
		}
		body, after, ok := cutBody(rest, h)
		if !ok || !h.quoted && expands(body) {
			return false
		}
		rest = after
	}
	return blank(rest)
}

// expands is whether an unquoted heredoc's body has a $(...), `...`, ${...}
// or $[...].
func expands(body string) bool {
	for _, x := range []string{"$(", "`", "${", "$["} {
		if strings.Contains(body, x) {
			return true
		}
	}
	return false
}

// cutBody splits off a heredoc's body from the lines of rest.
func cutBody(rest string, h heredoc) (body, after string, ok bool) {
	lines := strings.Split(rest, "\n")
	for j, l := range lines {
		if h.tabs {
			l = strings.TrimLeft(l, "\t")
		}
		if l == h.end {
			return strings.Join(lines[:j], "\n"), strings.Join(lines[j+1:], "\n"), true
		}
	}
	return "", "", false
}

// blank is whether text holds only blank lines and comments.
func blank(text string) bool {
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			return false
		}
	}
	return true
}

// command splits the first command of src into words as bash would: quotes
// '...' and "...", and backslash escapes; $'...' is marked and skipped. It stops
// at an unquoted newline, ;, &, | or comment, and at a $(...), `...`,
// ${...} or $[...], which it does not read: bash may run or fail on what
// they hold. A heredoc operator and its word are not words; other
// redirections and parentheses are marked, not read.
func command(src string) (c cmd) {
	var w strings.Builder
	in := false     // a word has begun
	doc := false    // the word is a heredoc's
	tabs := false   // and it was <<-
	quoted := false // a quote was in the word
	end := func() {
		switch {
		case in && doc:
			c.heredocs = append(c.heredocs, heredoc{w.String(), quoted, tabs})
		case doc:
			c.redirect = true // << without its word: bash fails
		case in:
			c.words = append(c.words, w.String())
		}
		in, doc, quoted = false, false, false
		w.Reset()
	}
	for i := 0; i < len(src); i++ {
		ch := src[i]
		j := 0 // a quote's end, from i; -1: never closed
		switch {
		case ch == ' ' || ch == '\t':
			if !doc || in {
				end()
			}
			continue
		case ch == '&' && strings.HasPrefix(src[i:], "&>") || ch == '|' && strings.HasPrefix(src[i:], "|&"):
			c.redirect = true
			end()
			c.rest, c.sep, c.closed = src[i+1:], ch, true
			return c
		case ch == '\n' || ch == ';' || ch == '&' || ch == '|':
			end()
			c.rest, c.sep, c.closed = src[i+1:], ch, true
			return c
		case ch == '#' && !in:
			end()
			if k := strings.IndexByte(src[i:], '\n'); k >= 0 {
				c.rest, c.sep, c.closed = src[i+k+1:], '\n', true
				return c
			}
			c.closed = true
			return c
		case ch == '<' && strings.HasPrefix(src[i:], "<<") && !strings.HasPrefix(src[i:], "<<<"):
			c.redirect = c.redirect || in // 2<<E or {fd}<<E: on another file descriptor
			end()
			doc = true
			if i++; i+1 < len(src) && src[i+1] == '-' {
				i, tabs = i+1, true
			}
			continue
		case ch == '<' || ch == '>':
			c.redirect = true
			w.WriteByte(ch)
		case ch == '(' || ch == ')':
			c.paren = true
			w.WriteByte(ch)
		case ch == '\\' && i+1 == len(src):
			continue // as before a newline: the runner's file may end in one
		case ch == '\\':
			if i++; src[i] == '\n' {
				continue // a backslash and a newline join two lines
			}
			quoted = true
			w.WriteByte(src[i])
		case ch == '\'':
			if j = strings.IndexByte(src[i+1:], '\''); j >= 0 {
				w.WriteString(src[i+1 : i+1+j])
				j++
			}
			quoted = true
		case ch == '`' || ch == '$' && strings.IndexByte("({[", at(src, i+1)) >= 0:
			c.expand = true
			return c
		case ch == '$' && at(src, i+1) == '\'': // read to its end only: a start call refuses it
			k := skip(src, i+1)
			j, quoted, c.ansi = shift(ansiEnd(src[k+1:]), k+1-i), true, true
		case ch == '"' || ch == '$' && at(src, i+1) == '"': // $"..." is translated: as "..."
			k := i
			if ch == '$' {
				k = skip(src, i+1)
			}
			if j = dquote(src[k+1:], &w); j == -2 {
				c.expand = true
				return c
			}
			j, quoted = shift(j, k+1-i), true
		default:
			w.WriteByte(ch)
		}
		if j < 0 {
			return c
		}
		in, i = true, i+j
	}
	end()
	c.closed = true
	return c
}

// shift moves an end found after an opener of n bytes back to the opener's
// start, and keeps -1.
func shift(j, n int) int {
	if j < 0 {
		return j
	}
	return j + n
}

// skip is i, or past the backslash-newline pairs at i, which bash drops.
func skip(s string, i int) int {
	for strings.HasPrefix(s[i:], "\\\n") {
		i += 2
	}
	return i
}

// at is the byte at skip(s, i), or 0 at the end.
func at(s string, i int) byte {
	if i = skip(s, i); i < len(s) {
		return s[i]
	}
	return 0
}

// dquote copies the inside of "..." to w, s starting after the quote, and
// returns the closing quote's place in s, -1 if there is none, or -2 at a
// $(...), `...`, ${...} or $[...]. A backslash escapes only $ ` " \ and a
// newline.
func dquote(s string, w *strings.Builder) int {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			return i
		case c == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0:
			if i++; s[i] != '\n' {
				w.WriteByte(s[i])
			}
		case c == '`' || c == '$' && strings.IndexByte("({[", at(s, i+1)) >= 0:
			return -2
		default:
			w.WriteByte(c)
		}
	}
	return -1
}

// ansiEnd is the place of the quote that ends a $'...' in s, which starts
// after its opening quote, or -1.
func ansiEnd(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
		} else if s[i] == '\'' {
			return i
		}
	}
	return -1
}
