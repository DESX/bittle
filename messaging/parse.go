package messaging

import (
	"fmt"
	"strconv"
	"strings"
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
	body := strings.Join(lines[i:], "\n")
	words, rest, sep, closed := command(body)
	if rest, ok := heredoc(words, rest); ok && closed && len(words) >= 2 && words[0] == p &&
		(words[1] == "done" || words[1] == "blocked") && (sep == 0 || sep == '\n' || sep == ';') && blank(rest) {
		return start{only: true}, ""
	}
	if len(words) < 2 || words[0] != p || words[1] != "start" {
		for j := i + 1; j < len(lines); j++ {
			if f := strings.Fields(lines[j]); len(f) > 1 && f[0] == p && f[1] == "start" {
				return st, fmt.Sprintf("The start call must be the first line of the reply, but yours is on line %d. Move it to the top, before every other command.", j+1)
			}
		}
		return st, none
	}
	if !closed {
		return st, "A quote in your start call is never closed, so bash would read the rest of the reply as its message. Close it, such as: " + example
	}
	if len(words) < 3 {
		return st, fmt.Sprintf(`The start call needs LEVEL, 1 to 4, and a message, such as: %s. Yours is: %s`, example, first)
	}
	n, err := strconv.Atoi(words[2])
	if err != nil || n < 1 || n > 4 {
		return st, fmt.Sprintf(`The start call's LEVEL must be 1, 2, 3 or 4, right after "%s start", then the message, such as: %s. Yours is: %s`, p, example, first)
	}
	st.level = n
	st.text = strings.TrimSpace(strings.Join(words[3:], " "))
	if st.text == "" {
		return st, fmt.Sprintf(`The start call has no message for the user. Write one after LEVEL, such as: %s. Yours is: %s`, example, first)
	}
	return st, ""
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

// heredoc takes the body of a heredoc that words open off rest, the text
// after their command. ok is false if the body has no end.
func heredoc(words []string, rest string) (after string, ok bool) {
	for i, w := range words {
		if !strings.HasPrefix(w, "<<") || strings.HasPrefix(w, "<<<") {
			continue
		}
		end := strings.TrimPrefix(w[2:], "-")
		if end == "" && i+1 < len(words) {
			end = words[i+1]
		}
		lines := strings.Split(rest, "\n")
		for j, l := range lines {
			if strings.TrimLeft(l, "\t") == end {
				return strings.Join(lines[j+1:], "\n"), true
			}
		}
		return "", false
	}
	return rest, true
}

// command splits the first command of src into words as bash would: quotes
// '...', "..." and $'...', backslash escapes, and $(...) and `...` kept as
// they are. It stops at an unquoted newline, ;, &, | or comment; rest is
// what follows that separator. closed is false if a quote is never closed.
func command(src string) (words []string, rest string, sep byte, closed bool) {
	var w strings.Builder
	in := false // a word has begun
	end := func() {
		if in {
			words, in = append(words, w.String()), false
			w.Reset()
		}
	}
	for i := 0; i < len(src); i++ {
		c := src[i]
		j := 0 // a quote's or a substitution's end, from i; -1: never closed
		switch {
		case c == ' ' || c == '\t':
			end()
			continue
		case c == '\n' || c == ';' || c == '&' || c == '|':
			end()
			return words, src[i+1:], c, true
		case c == '#' && !in:
			end()
			if k := strings.IndexByte(src[i:], '\n'); k >= 0 {
				return words, src[i+k+1:], '\n', true
			}
			return words, "", 0, true
		case c == '\\' && i+1 < len(src):
			if i++; src[i] == '\n' {
				continue // a backslash and a newline join two lines
			}
			w.WriteByte(src[i])
		case c == '\'':
			if j = strings.IndexByte(src[i+1:], '\''); j >= 0 {
				w.WriteString(src[i+1 : i+1+j])
				j++
			}
		case strings.HasPrefix(src[i:], "$'"):
			j = shift(ansiC(src[i+2:], &w), 2)
		case strings.HasPrefix(src[i:], `$"`): // a translated string: as "..."
			j = shift(dquote(src[i+2:], &w), 2)
		case c == '"':
			j = shift(dquote(src[i+1:], &w), 1)
		case strings.HasPrefix(src[i:], "$(") || c == '`':
			if j = subst(src[i:]); j >= 0 {
				w.WriteString(src[i : i+j+1])
			}
		default:
			w.WriteByte(c)
		}
		if j < 0 {
			return words, "", 0, false
		}
		in, i = true, i+j
	}
	end()
	return words, "", 0, true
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
// $ ` " \ and a newline; $(...) and `...` are kept as they are.
func dquote(s string, w *strings.Builder) int {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			return i
		case c == '\\' && i+1 < len(s) && strings.IndexByte("$`\"\\\n", s[i+1]) >= 0:
			if i++; s[i] != '\n' {
				w.WriteByte(s[i])
			}
		case strings.HasPrefix(s[i:], "$(") || c == '`':
			j := subst(s[i:])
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

// ansiC copies the inside of $'...' to w with its escapes made, s starting
// after the quote, and returns the closing quote's place in s, or -1.
func ansiC(s string, w *strings.Builder) int {
	esc := map[byte]string{'n': "\n", 't': "\t", 'r': "\r", 'e': "\x1b", 'a': "\a", '\\': "\\", '\'': "'", '"': "\""}
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\'':
			return i
		case s[i] == '\\' && i+1 < len(s):
			i++
			if e, ok := esc[s[i]]; ok {
				w.WriteString(e)
			} else {
				w.WriteString(s[i-1 : i+1])
			}
		default:
			w.WriteByte(s[i])
		}
	}
	return -1
}

// subst finds the end of the $(...) or `...` that s starts with: the place
// of its last byte, or -1. Parentheses are counted; quotes inside are not
// read, which is near enough for a message.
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
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return -1
}
