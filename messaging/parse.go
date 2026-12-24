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
	lines := strings.Split(strings.ReplaceAll(reply, "\r\n", "\n"), "\n")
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
		return st, fmt.Sprintf(`A reply without the start call may be only %s done TEXT or %s blocked TEXT, with a plain TEXT or a heredoc: no $(...) or backticks, no redirection, and no other command. Yours runs more, so open it with the start call, such as: %s`, p, p, example)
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
	case !c.closed:
		return st, "A quote in your start call is never closed, so bash would read the rest of the reply as its message. Close it, such as: " + example
	case c.redirect || len(c.heredocs) > 0:
		return st, "Your start call has a redirection (<, >, a heredoc, or <(...)), which bash would act on. Quote the message instead, such as: " + example
	case c.paren:
		return st, "Your start call has a ( or ) outside quotes, which bash fails on. Quote the message, such as: " + example
	case c.param:
		return st, "Your start call has ${...}, which bash may fail on, and the message is read before the program runs. Write it plainly, such as: " + example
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
	subst    bool     // a $(...) or `...`, quoted or not
	param    bool     // a ${...}, quoted or not
	heredocs []heredoc
}

// only is whether c alone is a whole reply that runs nothing but itself: a
// done or blocked call with plain words, or heredocs whose bodies come on
// the lines after it and expand nothing, and then only blank lines and
// comments.
func (c cmd) only() bool {
	if !c.closed || c.paren || c.subst || c.redirect {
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
		body, after, ok := cutBody(rest, h)
		if !ok || !h.quoted && (strings.Contains(body, "$(") || strings.Contains(body, "`")) {
			return false
		}
		rest = after
	}
	return blank(rest)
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
// '...', "..." and $'...' with its escapes, backslash escapes, and $(...)
// and `...` kept as they are. It stops at an unquoted newline, ;, &, | or
// comment. A heredoc operator and its word are not words; other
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
		j := 0 // a quote's or a substitution's end, from i; -1: never closed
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
		case strings.HasPrefix(src[i:], "$'"):
			j = shift(ansiC(src[i+2:], &w), 2)
			quoted = true
		case strings.HasPrefix(src[i:], `$"`): // a translated string: as "..."
			j = shift(dquote(src[i+2:], &w, &c.subst), 2)
			quoted, c.param = true, c.param || strings.Contains(src[i:i+max(j, 0)], "${")
		case ch == '"':
			j = shift(dquote(src[i+1:], &w, &c.subst), 1)
			quoted, c.param = true, c.param || strings.Contains(src[i:i+max(j, 0)], "${")
		case strings.HasPrefix(src[i:], "$(") || ch == '`':
			c.subst = true
			if j = subst(src[i:]); j >= 0 {
				w.WriteString(src[i : i+j+1])
			}
		case strings.HasPrefix(src[i:], "${"):
			c.param = true
			if j = param(src[i:], &c.subst); j >= 0 {
				w.WriteString(src[i : i+j+1])
			}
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

// dquote copies the inside of "..." to w, s starting after the quote, and
// returns the closing quote's place in s, or -1. A backslash escapes only
// $ ` " \ and a newline; $(...) and `...` are kept as they are, and marked
// in sub.
func dquote(s string, w *strings.Builder, sub *bool) int {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			return i
		case c == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0:
			if i++; s[i] != '\n' {
				w.WriteByte(s[i])
			}
		case strings.HasPrefix(s[i:], "$(") || c == '`' || strings.HasPrefix(s[i:], "${"):
			var j int
			if c == '$' && s[i+1] == '{' {
				j = param(s[i:], sub)
			} else {
				*sub, j = true, subst(s[i:])
			}
			if j < 0 {
				return -1
			}
			w.WriteString(s[i : i+j+1])
			i += j
		default:
			w.WriteByte(c)
		}
	}
	return -1
}

// ansiC copies the inside of $'...' to w with its escapes made, as bash
// makes them, s starting after the quote, and returns the closing quote's
// place in s, or -1.
func ansiC(s string, w *strings.Builder) int {
	esc := map[byte]string{'n': "\n", 't': "\t", 'r': "\r", 'e': "\x1b", 'E': "\x1b", 'a': "\a", 'b': "\b",
		'f': "\f", 'v': "\v", '\\': "\\", '\'': "'", '"': "\"", '?': "?"}
	digits := func(s string, max int, ok func(byte) bool) string {
		n := 0
		for n < max && n < len(s) && ok(s[n]) {
			n++
		}
		return s[:n]
	}
	hex := func(c byte) bool { return strings.IndexByte("0123456789abcdefABCDEF", c) >= 0 }
	for i := 0; i < len(s); i++ {
		if s[i] == '\'' {
			return i
		}
		if s[i] != '\\' || i+1 == len(s) {
			w.WriteByte(s[i])
			continue
		}
		i++
		c := s[i]
		if e, ok := esc[c]; ok {
			w.WriteString(e)
			continue
		}
		var d string
		base, max := 16, map[byte]int{'x': 2, 'u': 4, 'U': 8}[c]
		switch {
		case max > 0:
			d = digits(s[i+1:], max, hex)
		case c >= '0' && c <= '7':
			base, d = 8, digits(s[i:], 3, func(c byte) bool { return c >= '0' && c <= '7' })
			i--
		case c == 'c' && i+1 < len(s):
			i++
			w.WriteByte(s[i] & 0x1f)
			continue
		}
		if d == "" {
			w.WriteString(s[i-1 : i+1]) // not an escape: kept, as bash keeps it
			continue
		}
		n, _ := strconv.ParseUint(d, base, 32)
		if i += len(d); c == 'u' || c == 'U' {
			w.WriteRune(rune(n))
		} else {
			w.WriteByte(byte(n))
		}
	}
	return -1
}

// param finds the end of the ${...} that s starts with, as subst does, and
// marks in sub a substitution inside it.
func param(s string, sub *bool) int {
	var discard strings.Builder
	for i := 2; i < len(s); i++ {
		j := 0
		switch {
		case s[i] == '}':
			return i
		case s[i] == '\\':
			j = 1
		case s[i] == '\'':
			if j = strings.IndexByte(s[i+1:], '\''); j >= 0 {
				j++
			}
		case s[i] == '"':
			j = shift(dquote(s[i+1:], &discard, sub), 1)
		case strings.HasPrefix(s[i:], "${"):
			j = param(s[i:], sub)
		case strings.HasPrefix(s[i:], "$(") || s[i] == '`':
			*sub, j = true, subst(s[i:])
		}
		if j < 0 {
			return -1
		}
		i += j
	}
	return -1
}

// subst finds the end of the $(...) or `...` that s starts with: the place
// of its last byte, or -1. Inside $(...) parentheses are counted, and
// quotes, escapes and nested substitutions are skipped whole, so $(echo ")")
// is one; a case pattern's lone ) is not known.
func subst(s string) int {
	if s[0] == '`' {
		for i := 1; i < len(s); i++ {
			if s[i] == '\\' {
				i++
			} else if s[i] == '`' {
				return i
			}
		}
		return -1
	}
	depth := 0
	var discard strings.Builder
	var sub bool
	for i := 1; i < len(s); i++ {
		j := 0
		switch s[i] {
		case '\\':
			j = 1
		case '\'':
			if j = strings.IndexByte(s[i+1:], '\''); j >= 0 {
				j++
			}
		case '"':
			j = shift(dquote(s[i+1:], &discard, &sub), 1)
		case '`':
			j = subst(s[i:])
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i
			}
		}
		if j < 0 {
			return -1
		}
		i += j
	}
	return -1
}
