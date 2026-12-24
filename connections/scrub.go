package connections

// Keeping secrets out of what an endpoint sends back: an error's text is
// scrubbed, a reply that holds a secret is refused.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
)

// minSecret is the shortest secret a login takes: real keys and passwords
// are longer, and a piece of a shorter one could not be told from chance.
const minSecret = 8

// secrets are what a request must not get back, in three kinds.
type secrets struct {
	strong  []string // what was sent or typed as a secret: key, password, token, the Basic pair
	weak    []string // what is only half secret: the key ID, user:password; kept out of errors only
	wrapped []string // whole header values, such as "Bearer KEY": only their base64 forms count
}

// forms gives the ways s may come back: as it is, URL-encoded (as a query
// and as a path), escaped in a JSON string (with and without HTML escapes),
// and in base64 (standard and URL, padded and raw).
func forms(s string) []string {
	out := []string{s, url.QueryEscape(s), url.PathEscape(s)}
	for _, html := range []bool{true, false} {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(html)
		enc.Encode(s)
		j := strings.TrimSpace(b.String())
		out = append(out, j[1:len(j)-1]) // without the quotes
	}
	return append(out, base64s(s)...)
}

func base64s(s string) []string {
	var out []string
	for _, e := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		out = append(out, e.EncodeToString([]byte(s)))
	}
	return out
}

// finder knows every piece of n bytes of every form of some secrets,
// without case: an endpoint may change a key's case as it echoes it.
type finder struct {
	n     int
	grams map[string]bool
}

func newFinder(n int, plain []string, wrapped []string) finder {
	f := finder{n: n, grams: map[string]bool{}}
	add := func(s string) {
		s = lower(s)
		for i := 0; i+n <= len(s); i++ {
			f.grams[s[i:i+n]] = true
		}
	}
	for _, s := range plain {
		for _, v := range forms(s) {
			add(v)
		}
	}
	for _, s := range wrapped {
		for _, v := range base64s(s) {
			add(v)
		}
	}
	return f
}

// lower lowers ASCII letters only, so the text keeps its length.
func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// hidden marks each byte of t that is in a piece of a secret.
func (f finder) hidden(t string) ([]bool, bool) {
	if len(f.grams) == 0 {
		return nil, false
	}
	l := lower(t)
	var hide []bool
	for i := 0; i+f.n <= len(l); i++ {
		if f.grams[l[i:i+f.n]] {
			if hide == nil {
				hide = make([]bool, len(t))
			}
			for j := i; j < i+f.n; j++ {
				hide[j] = true
			}
		}
	}
	return hide, hide != nil
}

func (f finder) holds(t string) bool {
	_, ok := f.hidden(t)
	return ok
}

// clean puts [hidden] in place of each run of bytes in a piece of a secret.
func (f finder) clean(t string) string {
	hide, ok := f.hidden(t)
	if !ok {
		return t
	}
	var b strings.Builder
	for i := 0; i < len(t); i++ {
		if !hide[i] {
			b.WriteByte(t[i])
		} else if i == 0 || !hide[i-1] {
			b.WriteString("[hidden]")
		}
	}
	return strings.ToValidUTF8(b.String(), "")
}

// errorFinder looks for pieces of 4 bytes: an endpoint may echo a key's
// end, as OpenAI does ("sk-...abcd").
func (s secrets) errorFinder() finder {
	return newFinder(4, append(append([]string(nil), s.strong...), s.weak...), s.wrapped)
}

// replyFinder looks for pieces of 8 bytes of the strong secrets: in a
// program, pieces of 4 would be ordinary words ("proj" of "sk-proj-").
func (s secrets) replyFinder() finder { return newFinder(8, s.strong, s.wrapped) }

// scrub takes every piece of a secret out of an error's text, keeping its
// type. An error with nothing to hide is returned as it was.
func scrub(err error, f finder) error {
	if err == nil {
		return nil
	}
	var login *backend.LoginError
	var quota *backend.QuotaError
	switch {
	case errors.As(err, &login):
		return &backend.LoginError{Msg: f.clean(login.Msg)}
	case errors.As(err, &quota):
		return &backend.QuotaError{Until: quota.Until, Msg: f.clean(quota.Msg)}
	}
	if t := f.clean(err.Error()); t != err.Error() {
		return errors.New(t)
	}
	return err // such as ErrSilent, still wrapped
}

// errEcho is a reply refused for holding a secret.
var errEcho = errors.New("the reply held a piece of the connection's login, so it was refused: the endpoint may be echoing what it is sent")

// replyGuard passes a reply's streamed parts on once they are seen to hold
// no piece of a secret. It holds back the last n-1 bytes, since a piece may
// begin there and end in the next part. At the first piece it stops the
// request, and passes nothing more on.
type replyGuard struct {
	f       finder
	part    func(string)
	stop    func()
	tail    string // the end of what was passed on, n-1 bytes at most
	pending string // what is held back
	leaked  bool
}

func (g *replyGuard) take(p string) {
	if g.leaked {
		return
	}
	g.pending += p
	if g.f.holds(g.tail + g.pending) {
		g.leaked = true
		g.pending = ""
		g.stop()
		return
	}
	cut := len(g.pending) - (g.f.n - 1)
	for cut > 0 && !utf8.RuneStart(g.pending[cut]) {
		cut--
	}
	if cut > 0 {
		g.pass(g.pending[:cut])
		g.pending = g.pending[cut:]
	}
}

func (g *replyGuard) pass(s string) {
	g.part(s)
	g.tail += s
	if len(g.tail) > g.f.n-1 {
		g.tail = g.tail[len(g.tail)-(g.f.n-1):]
	}
}

// end passes on what is held back, or refuses the reply.
func (g *replyGuard) end(reply host.Reply, err error) (host.Reply, error) {
	if g.leaked || g.f.holds(reply.Text) {
		return host.Reply{}, errEcho
	}
	if g.pending != "" {
		g.pass(g.pending)
		g.pending = ""
	}
	return reply, err
}
