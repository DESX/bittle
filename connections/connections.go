// Package connections holds named model connections and their logins. A
// definition (name, URL, model, method) is kept in trak; a credential is held
// in this process's memory only, so after a restart a connection that needs
// one is "needs login". Model gives a host.Model by connection name, built
// with backend.NewHTTP and the held login's headers. docs/ARCHITECTURE.md,
// section 4, is its contract.
package connections

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

// The states of a connection.
const (
	Ready      = "ready"
	NeedsLogin = "needs login"
	Failing    = "failing"
)

// Def is what is kept of a connection: never a secret.
type Def struct {
	Name   string `json:"name" trak:"name"`
	URL    string `json:"url" trak:"url"`                 // up to the version, such as http://127.0.0.1:11434/v1
	Model  string `json:"model,omitempty" trak:"model"`   // sent as "model"; empty: none
	Method string `json:"method" trak:"method"`           // one of Methods
	Header string `json:"header,omitempty" trak:"header"` // header: the header's name
	Env    string `json:"env,omitempty" trak:"env"`       // env: the variable that holds the key
	File   string `json:"file,omitempty" trak:"file"`     // file: the file that holds the key
	Token  string `json:"token,omitempty" trak:"token"`   // token: where the typed key is traded for a token
	Scope  string `json:"scope,omitempty" trak:"scope"`   // token: the scope asked for
}

// Connection is a definition with its state.
type Connection struct {
	Def
	State   string `json:"state"`             // Ready, NeedsLogin or Failing
	Error   string `json:"error,omitempty"`   // the last error, with no part of a credential
	Expires int64  `json:"expires,omitempty"` // ms since 1970: when the held token ends; 0: not known
}

// Options are what the module needs from the application.
type Options struct {
	// Client makes the requests: to the model and, for the token method, to
	// the token URL. nil: one that follows no redirects, since a redirect
	// would carry the login elsewhere.
	Client *http.Client
	// Changed is told of a connection whose state changed, such as after a
	// 401, on the goroutine that saw it. It must not block.
	Changed func(c Connection)
}

// Connections is the module. Its methods may be called from any goroutine.
type Connections struct {
	o  Options
	mu sync.Mutex
	w  *trak.Writer // nil until Load
	m  map[string]*conn
}

type conn struct {
	def   Def
	cred  *cred
	state string // "": as the method and the login say; else NeedsLogin or Failing, from the last request
	err   string
}

// cred is a login, held in memory only.
type cred struct {
	headers http.Header
	secrets []string // what an error text must not hold a piece of
	expires time.Time
}

const schemaRoot = "  connections: list(connections_def), # connections: model connections, the last item of a name wins\n"

const schemaTypes = `
# A model connection. It never holds a credential: a login is held in memory only.
object connections_def {
  name: str,
  url: str = "",
  model: str = "",
  method: str = "",
  header: str = "",               # method header: the header's name
  env: str = "",                  # method env: the variable that holds the key
  file: str = "",                 # method file: the file that holds the key
  token: str = "",                # method token: the URL that trades the typed key for a token
  scope: str = "",                # method token: the scope
  removed: bool = false,          # deleted
}
`

// New makes the module. Pass Module in host.Options.Modules, then Load with
// the host's file once it is open.
func New(o Options) *Connections {
	if o.Client == nil {
		o.Client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &Connections{o: o, m: map[string]*conn{}}
}

// Module gives the record the module's list. It adds no commands: the agent
// has nothing to do with logins.
func (c *Connections) Module() host.Module {
	return host.Module{Name: "connections", Root: schemaRoot, Types: schemaTypes}
}

// Load reads the definitions from the host's file, such as h.File(), and
// writes there from then on. Before it, Model takes any name.
func (c *Connections) Load(w *trak.Writer) error {
	l, err := w.Latest().List("connections")
	if err != nil {
		return fmt.Errorf("connections: the record has no list of them (is Module in host.Options?): %w", err)
	}
	items, err := trak.Items[struct {
		Def
		Removed bool `trak:"removed"`
	}](l, 0, l.Len())
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.w = w
	for _, it := range items {
		delete(c.m, it.Name)
		if !it.Removed {
			c.m[it.Name] = &conn{def: it.Def}
		}
	}
	return nil
}

// List gives every connection, by name.
func (c *Connections) List() []Connection {
	c.mu.Lock()
	out := make([]Connection, 0, len(c.m))
	for _, k := range c.m {
		out = append(out, k.view())
	}
	c.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get gives one connection.
func (c *Connections) Get(name string) (Connection, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := c.m[name]
	if k == nil {
		return Connection{}, fmt.Errorf("no connection %q", name)
	}
	return k.view(), nil
}

// view is the connection as it is now. The caller holds c.mu.
func (k *conn) view() Connection {
	v := Connection{Def: k.def, State: Ready}
	switch {
	case k.state != "":
		v.State, v.Error = k.state, k.err
	case typed[k.def.Method] != nil && k.cred == nil:
		v.State = NeedsLogin
	case k.cred != nil && !k.cred.expires.IsZero() && time.Now().After(k.cred.expires):
		v.State, v.Error = NeedsLogin, "the token has expired"
	case k.def.Method == "env" && strings.TrimSpace(os.Getenv(k.def.Env)) == "":
		v.State, v.Error = NeedsLogin, "the environment variable "+k.def.Env+" holds no key"
	case k.def.Method == "file":
		if _, err := os.Stat(k.def.File); err != nil {
			v.State, v.Error = NeedsLogin, "the key file can't be read"
		}
	}
	if k.cred != nil && !k.cred.expires.IsZero() {
		v.Expires = k.cred.expires.UnixMilli()
	}
	return v
}

var (
	validName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	validHeader = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)
	validEnv    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	// Headers the adapter sets itself, or that would confuse the request.
	reserved = map[string]bool{"Content-Type": true, "Accept": true, "Host": true, "Content-Length": true,
		"Transfer-Encoding": true, "Connection": true, "Cookie": true}
)

// check tidies a definition and refuses one that can't work, or that would
// keep a secret: a URL with a login or a query in it.
func check(d Def) (Def, error) {
	for _, p := range []*string{&d.Name, &d.URL, &d.Model, &d.Method, &d.Header, &d.Env, &d.File, &d.Token, &d.Scope} {
		if *p = strings.TrimSpace(*p); len(*p) > 2000 || strings.ContainsAny(*p, "\x00\r\n\t") {
			return d, errors.New("each field is one line of at most 2000 bytes")
		}
	}
	keep := Def{Name: d.Name, URL: d.URL, Model: d.Model, Method: d.Method}
	switch d.Method {
	case "header":
		keep.Header = http.CanonicalHeaderKey(d.Header)
		if !validHeader.MatchString(d.Header) || reserved[keep.Header] {
			return d, errors.New("the header's name must be letters, digits and dashes, and not one the request sets itself")
		}
	case "env":
		if keep.Env = d.Env; !validEnv.MatchString(d.Env) {
			return d, errors.New("the environment variable's name must be letters, digits and _")
		}
	case "file":
		if keep.File = d.File; d.File == "" {
			return d, errors.New("name the file that holds the key")
		}
	case "token":
		keep.Token, keep.Scope = d.Token, d.Scope
		if err := plainURL(d.Token); err != nil {
			return d, fmt.Errorf("the token URL: %w", err)
		}
	case "none", "bearer", "basic":
	default:
		return d, fmt.Errorf("the method must be one of %s", strings.Join(Methods, ", "))
	}
	if !validName.MatchString(d.Name) {
		return d, errors.New("a connection's name is letters, digits, dots, _ and dashes, at most 64")
	}
	if err := plainURL(d.URL); err != nil {
		return d, err
	}
	_, err := backend.NewHTTP(backend.HTTPOptions{URL: d.URL})
	return keep, err
}

func plainURL(s string) error {
	u, err := url.Parse(s)
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https"):
		return errors.New("the url must start with http:// or https:// and name a host")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return errors.New("the url holds no login, query or fragment: a login goes in through a method")
	}
	return nil
}

// Put adds a definition, or with old set replaces that one, which may have
// another name. A change of where or how it logs in forgets the login.
func (c *Connections) Put(old string, d Def) (Connection, error) {
	d, err := check(d)
	if err != nil {
		return Connection{}, err
	}
	c.mu.Lock()
	if c.w == nil {
		c.mu.Unlock()
		return Connection{}, errors.New("connections are not loaded yet")
	}
	prev := c.m[old]
	switch {
	case old != "" && prev == nil:
		err = fmt.Errorf("no connection %q", old)
	case d.Name != old && c.m[d.Name] != nil:
		err = fmt.Errorf("there is already a connection %q", d.Name)
	}
	if err == nil {
		err = c.w.Together(func(g *trak.Group) error {
			if old != "" && old != d.Name {
				if _, err := g.Append("connections", map[string]any{"name": old, "removed": true}); err != nil {
					return err
				}
			}
			_, err := g.Append("connections", map[string]any{"name": d.Name, "url": d.URL, "model": d.Model,
				"method": d.Method, "header": d.Header, "env": d.Env, "file": d.File, "token": d.Token, "scope": d.Scope})
			return err
		})
	}
	if err != nil {
		c.mu.Unlock()
		return Connection{}, err
	}
	k := &conn{def: d}
	if prev != nil {
		delete(c.m, old)
		if same := prev.def; same.URL == d.URL && same.Method == d.Method && same.Header == d.Header && same.Token == d.Token && same.Scope == d.Scope {
			k.cred = prev.cred
		}
	}
	c.m[d.Name] = k
	v := k.view()
	c.mu.Unlock()
	c.tell(v)
	return v, nil
}

// Delete forgets a connection and its login.
func (c *Connections) Delete(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m[name] == nil || c.w == nil {
		return fmt.Errorf("no connection %q", name)
	}
	if _, err := c.w.Append("connections", map[string]any{"name": name, "removed": true}); err != nil {
		return err
	}
	delete(c.m, name)
	return nil
}

// Login logs a connection in with what the person typed, the fields of its
// method (Fields). Nothing of it is kept but in memory.
func (c *Connections) Login(ctx context.Context, name string, values map[string]string) (Connection, error) {
	d, err := c.Get(name)
	if err != nil {
		return d, err
	}
	cr, err := c.login(ctx, d.Def, values)
	if err != nil {
		return d, err
	}
	return c.set(name, func(k *conn) { k.cred, k.state, k.err = cr, "", "" })
}

// Logout forgets a connection's login.
func (c *Connections) Logout(name string) (Connection, error) {
	return c.set(name, func(k *conn) { k.cred, k.state, k.err = nil, "", "" })
}

// set changes a connection and tells of it if its state changed.
func (c *Connections) set(name string, f func(k *conn)) (Connection, error) {
	c.mu.Lock()
	k := c.m[name]
	if k == nil {
		c.mu.Unlock()
		return Connection{}, fmt.Errorf("no connection %q", name)
	}
	was := k.view()
	f(k)
	v := k.view()
	c.mu.Unlock()
	if v != was {
		c.tell(v)
	}
	return v, nil
}

func (c *Connections) tell(v Connection) {
	if c.o.Changed != nil {
		c.o.Changed(v)
	}
}

// Model gives the model of a connection, for a session's Spec. It reads the
// connection again at each request, so an edit or a login counts at once. A
// LoginError from a request turns the connection to NeedsLogin and forgets
// that login; any other failure to Failing. Every error it returns has no
// piece of a credential in it, since the host records it.
func (c *Connections) Model(name string) (host.Model, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.w != nil && c.m[name] == nil {
		return nil, fmt.Errorf("no connection %q", name)
	}
	return model{c, name}, nil
}

type model struct {
	c    *Connections
	name string
}

func (m model) Chat(ctx context.Context, r host.Request, part func(string)) (host.Reply, error) {
	c := m.c
	c.mu.Lock()
	k := c.m[m.name]
	if k == nil {
		c.mu.Unlock()
		return host.Reply{}, fmt.Errorf("no connection %q", m.name)
	}
	d, cr := k.def, k.cred
	c.mu.Unlock()
	o := backend.HTTPOptions{URL: d.URL, Model: d.Model, Client: c.o.Client}
	switch d.Method {
	case "env":
		o.KeyEnv = d.Env
	case "file":
		o.KeyFile = d.File
	case "none":
	default:
		o.Headers = func() (http.Header, error) {
			switch {
			case cr == nil:
				return nil, errors.New("not logged in")
			case !cr.expires.IsZero() && time.Now().After(cr.expires):
				return nil, errors.New("the token has expired")
			}
			return cr.headers.Clone(), nil
		}
	}
	h, err := backend.NewHTTP(o)
	if err != nil {
		return host.Reply{}, err
	}
	reply, err := h.Chat(ctx, r, part)
	return reply, c.after(m.name, d, cr, err, ctx.Err() != nil)
}

// after scrubs a request's error and keeps the state in step with its end,
// unless it was cancelled.
func (c *Connections) after(name string, d Def, cr *cred, err error, cancelled bool) error {
	var secrets []string
	if cr != nil {
		secrets = cr.secrets
	}
	switch d.Method { // the key the adapter read itself
	case "env":
		secrets = append(secrets, os.Getenv(d.Env))
	case "file":
		b, _ := os.ReadFile(d.File)
		secrets = append(secrets, strings.TrimSpace(string(b)))
	}
	if err = scrub(err, secrets); cancelled {
		return err
	}
	var login *backend.LoginError
	c.set(name, func(k *conn) {
		if k.cred != cr || k.def != d {
			return // logged in again or changed meanwhile: this answer is old
		}
		switch {
		case err == nil:
			k.state, k.err = "", ""
		case errors.As(err, &login):
			k.cred, k.state, k.err = nil, NeedsLogin, err.Error()
		default:
			k.state, k.err = Failing, err.Error()
		}
	})
	return err
}

// Check sends a tiny request and gives the state after it.
func (c *Connections) Check(ctx context.Context, name string) (Connection, error) {
	m, err := c.Model(name)
	if err != nil {
		return Connection{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	m.Chat(ctx, host.Request{Kind: "check", MaxTokens: 16,
		Messages: []host.Message{{Role: "user", Text: "Reply with the one word: ok"}}}, func(string) {})
	return c.Get(name)
}

// scrub takes every piece of 4 bytes or more of each secret out of an
// error's text, keeping its type: an endpoint may echo a key, or its end.
func scrub(err error, secrets []string) error {
	if err == nil {
		return nil
	}
	grams := map[string]bool{}
	for _, s := range secrets {
		for i := 0; i+4 <= len(s); i++ {
			grams[s[i:i+4]] = true
		}
	}
	clean := func(t string) string {
		hide := make([]bool, len(t))
		for i := 0; i+4 <= len(t); i++ {
			if grams[t[i:i+4]] {
				hide[i], hide[i+1], hide[i+2], hide[i+3] = true, true, true, true
			}
		}
		var b strings.Builder
		for i := 0; i < len(t); i++ {
			if !hide[i] {
				b.WriteByte(t[i])
			} else if i == 0 || !hide[i-1] {
				b.WriteString("[hidden]")
			}
		}
		return b.String()
	}
	var login *backend.LoginError
	var quota *backend.QuotaError
	switch {
	case errors.As(err, &login):
		return &backend.LoginError{Msg: clean(login.Msg)}
	case errors.As(err, &quota):
		return &backend.QuotaError{Until: quota.Until, Msg: clean(quota.Msg)}
	}
	if t := clean(err.Error()); t != err.Error() {
		return errors.New(t)
	}
	return err // such as ErrSilent, still wrapped
}
