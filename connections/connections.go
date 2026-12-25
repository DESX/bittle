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
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/host"
	trak "github.com/desx/trak/go"
)

// The states of a connection.
const (
	Ready      = "ready"
	NeedsLogin = "needs login"
	Failing    = "failing"
	Deleted    = "deleted" // only in what Options.Changed is told, after a Delete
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
	// PlainHTTP lets a login go over plain http:// to a host that is not
	// loopback, where anyone on the way can read it. Without it, such a
	// login, and a request with an env or file key, is refused.
	PlainHTTP bool `json:"plain_http,omitempty" trak:"plain_http"`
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
	// would carry the login elsewhere. A Client given is copied, and its
	// copy refuses every redirect to another scheme, host or port; within
	// the same origin its own CheckRedirect decides.
	Client *http.Client
	// Changed is told of a connection whose state changed, such as after a
	// 401, on the goroutine that saw it, and of a deleted one, with the
	// state Deleted. It must not block.
	Changed func(c Connection)
	// Logf is told of what Load skips; it is never given a secret. nil: log.Printf.
	Logf func(format string, args ...any)
}

// Connections is the module. Its methods may be called from any goroutine.
type Connections struct {
	o     Options
	write sync.Mutex                            // one change of the record at a time, held while it is written; never on the host's loop
	mu    sync.Mutex                            // guards what follows; never held while the record is written, since Model runs on the loop
	put   func(then func(), items ...any) error // records items in the list, as one group, and runs then once it is written; nil until Attach or Load
	m     map[string]*conn
}

type conn struct {
	def    Def
	cred   *cred
	state  string // "": as the method and the login say; else NeedsLogin or Failing, from the last request
	err    string
	logout int // Logouts so far, so a login under way when one came is dropped
}

// cred is a login, held in memory only.
type cred struct {
	headers http.Header
	secrets secrets // what an error text or a reply must not hold a piece of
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
  plain_http: bool = false,       # a login may go over http:// to a host that is not loopback
  removed: bool = false,          # deleted
}
`

// New makes the module. Pass Module in host.Options.Modules, then Attach
// the host once it is open.
func New(o Options) *Connections {
	o.Client = sameOrigin(o.Client)
	if o.Logf == nil {
		o.Logf = log.Printf
	}
	return &Connections{o: o, m: map[string]*conn{}}
}

// sameOrigin gives a copy of cl that follows no redirect to another
// scheme, host or port, which would carry a login's headers, or a token
// request's secret (307 and 308 send the body again), elsewhere. nil: one
// that follows none.
func sameOrigin(cl *http.Client) *http.Client {
	if cl == nil {
		return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	cp, own := *cl, cl.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if origin(req.URL) != origin(via[0].URL) {
			return http.ErrUseLastResponse // answered as the redirect itself, an error
		}
		if own != nil {
			return own(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}
	return &cp
}

func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return u.Scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// Module gives the record the module's list. It adds no commands: the agent
// has nothing to do with logins.
func (c *Connections) Module() host.Module {
	return host.Module{Name: "connections", Root: schemaRoot, Types: schemaTypes}
}

// Attach reads the definitions from the host's record, and records each
// change through h.Append from then on, so that each has its host event,
// "root.connections", which web's event stream passes on. Before it, Model
// takes any name.
func (c *Connections) Attach(h *host.Host) error {
	return c.read(h.File(), func(then func(), items ...any) error {
		_, err := h.AppendThen("connections", then, items...) // memory changes before the event is told
		return err
	})
}

// Load reads the definitions from w, such as h.File(), and writes to w
// directly from then on.
//
// Deprecated: its changes have no host events, so a UI does not hear of
// them; use Attach.
func (c *Connections) Load(w *trak.Writer) error {
	return c.read(w, func(then func(), items ...any) error {
		err := w.Together(func(g *trak.Group) error {
			for _, it := range items {
				if _, err := g.Append("connections", it); err != nil {
					return err
				}
			}
			return nil
		})
		if err == nil {
			then()
		}
		return err
	})
}

func (c *Connections) read(w *trak.Writer, put func(then func(), items ...any) error) error {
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
	c.write.Lock()
	defer c.write.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.put = put
	for i, it := range items {
		delete(c.m, it.Name) // the last item of a name wins, even one that is skipped
		if it.Removed {
			continue
		}
		d, err := check(it.Def)
		if err != nil {
			c.o.Logf("connections: item %d of the record's list is skipped: %v", i, err)
			continue
		}
		delete(c.m, d.Name)
		c.m[d.Name] = &conn{def: d}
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
	keep := Def{Name: d.Name, URL: d.URL, Model: d.Model, Method: d.Method, PlainHTTP: d.PlainHTTP}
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
	c.write.Lock() // the checks below hold until the change is in memory
	defer c.write.Unlock()
	c.mu.Lock()
	put, prev := c.put, c.m[old]
	switch {
	case put == nil:
		err = errors.New("connections are not loaded yet")
	case old != "" && prev == nil:
		err = fmt.Errorf("no connection %q", old)
	case d.Name != old && c.m[d.Name] != nil:
		err = fmt.Errorf("there is already a connection %q", d.Name)
	}
	c.mu.Unlock()
	if err != nil {
		return Connection{}, err
	}
	var items []any
	if old != "" && old != d.Name {
		items = append(items, map[string]any{"name": old, "removed": true})
	}
	items = append(items, map[string]any{"name": d.Name, "url": d.URL, "model": d.Model,
		"method": d.Method, "header": d.Header, "env": d.Env, "file": d.File, "token": d.Token, "scope": d.Scope,
		"plain_http": d.PlainHTTP})
	var v Connection
	keep := func() { // on the host's loop, before the change's event is told
		c.mu.Lock()
		defer c.mu.Unlock()
		k := &conn{def: d}
		if prev := c.m[old]; prev != nil { // a login may have come meanwhile
			delete(c.m, old)
			if same := prev.def; same.URL == d.URL && same.Method == d.Method && same.Header == d.Header && same.Token == d.Token &&
				same.Scope == d.Scope && same.PlainHTTP == d.PlainHTTP {
				k.cred = prev.cred
			}
		}
		c.m[d.Name] = k
		v = k.view()
	}
	if err := put(keep, items...); err != nil { // one group: a rename is whole or not at all
		return Connection{}, err
	}
	c.tell(v)
	return v, nil
}

// Delete forgets a connection and its login, and tells Changed.
func (c *Connections) Delete(name string) error {
	c.write.Lock()
	defer c.write.Unlock()
	c.mu.Lock()
	put, k := c.put, c.m[name]
	c.mu.Unlock()
	if k == nil || put == nil {
		return fmt.Errorf("no connection %q", name)
	}
	forget := func() { // on the host's loop, before the change's event is told
		c.mu.Lock()
		defer c.mu.Unlock()
		if x := c.m[name]; x != nil {
			k = x
		}
		delete(c.m, name)
	}
	if err := put(forget, map[string]any{"name": name, "removed": true}); err != nil {
		return err
	}
	c.tell(Connection{Def: k.def, State: Deleted})
	return nil
}

// Login logs a connection in with what the person typed, the fields of its
// method (Fields). Nothing of it is kept but in memory. With "url" among
// the values, as the widget sends the URL its form showed, the login is
// refused unless that is the connection's URL now. The login is set only
// on the definition it was made for: if the connection was edited, deleted
// or logged out while it was under way (a token exchange takes up to 30 s),
// it is dropped with an error.
func (c *Connections) Login(ctx context.Context, name string, values map[string]string) (Connection, error) {
	c.mu.Lock()
	k := c.m[name]
	if k == nil {
		c.mu.Unlock()
		return Connection{}, fmt.Errorf("no connection %q", name)
	}
	d, logouts, now := k.def, k.logout, k.view()
	c.mu.Unlock()
	v := make(map[string]string, len(values))
	for f, s := range values {
		v[f] = s
	}
	if u, ok := v["url"]; ok {
		delete(v, "url")
		if strings.TrimSpace(u) != d.URL {
			return now, fmt.Errorf("the connection's URL is now %s: it was changed since this form was opened, so look at it again before you log in", d.URL)
		}
	}
	if err := plainHTTP(d); err != nil {
		return now, err
	}
	cr, err := c.login(ctx, d, v)
	if err != nil {
		return now, err
	}
	c.mu.Lock()
	if c.m[name] != k || k.def != d || k.logout != logouts {
		c.mu.Unlock()
		return now, errors.New("the connection was edited, deleted or logged out while the login was under way, so the login was dropped: look at it again and log in")
	}
	was := k.view()
	k.cred, k.state, k.err = cr, "", ""
	now = k.view()
	c.mu.Unlock()
	if now != was {
		c.tell(now)
	}
	return now, nil
}

// plainHTTP refuses a login that would go over plain http:// to a host
// that is not loopback, unless the definition allows it.
func plainHTTP(d Def) error {
	if d.PlainHTTP || d.Method == "none" {
		return nil
	}
	for _, s := range []string{d.URL, d.Token} {
		u, err := url.Parse(s)
		if s == "" || err != nil || u.Scheme != "http" {
			continue
		}
		if h := u.Hostname(); !strings.EqualFold(h, "localhost") && !net.ParseIP(h).IsLoopback() {
			return fmt.Errorf("the login would go over plain http:// to %s, where anyone on the way can read it: use https://, or allow plain http in the connection's definition", u.Host)
		}
	}
	return nil
}

// Logout forgets a connection's login, and drops a login under way.
func (c *Connections) Logout(name string) (Connection, error) {
	return c.set(name, func(k *conn) { k.cred, k.state, k.err = nil, "", ""; k.logout++ })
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
//
// The name "" is the default: at each request, the first connection by name
// that can log in, else the first by name, so one added or logged in later
// counts. A connection that can log in is Ready or Failing: only one that
// needs a login (NeedsLogin, such as an env key not set) is passed over, so
// that one failed request never moves the default's sessions to another
// connection, which may be another provider. It is taken with no connection
// too; a request then fails.
func (c *Connections) Model(name string) (host.Model, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if name != "" && c.put != nil && c.m[name] == nil {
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
	name := m.name
	if name == "" {
		name = c.first()
	}
	k := c.m[name]
	if k == nil {
		c.mu.Unlock()
		if name == "" {
			return host.Reply{}, errors.New("no model connection: add one")
		}
		return host.Reply{}, fmt.Errorf("no connection %q", name)
	}
	d, cr := k.def, k.cred
	c.mu.Unlock()
	var sec secrets
	if cr != nil {
		sec = cr.secrets
	}
	headers, err := c.headers(d, cr, &sec)
	if err != nil {
		return host.Reply{}, c.after(name, d, cr, sec, err, false)
	}
	h, err := backend.NewHTTP(backend.HTTPOptions{URL: d.URL, Model: d.Model, Client: c.o.Client,
		Headers: func() (http.Header, error) { return headers, nil }})
	if err != nil {
		return host.Reply{}, err
	}
	ctx2, stop := context.WithCancel(ctx)
	defer stop()
	g := &replyGuard{f: sec.replyFinder(), part: part, stop: stop}
	reply, err := g.end(h.Chat(ctx2, r, g.take))
	return reply, c.after(name, d, cr, sec, err, ctx.Err() != nil)
}

// first is the default connection's name: the first by name that does not
// need a login (Ready or Failing), else the first by name; "" with none.
// The caller holds c.mu.
func (c *Connections) first() string {
	names := make([]string, 0, len(c.m))
	for n := range c.m {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if c.m[n].view().State != NeedsLogin {
			return n
		}
	}
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// Default is the name of the connection that Model("") would ask now: the
// first by name that does not need a login, Ready or Failing, else the first
// by name; "" with none. A Failing one stays the default (see Model).
func (c *Connections) Default() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.first()
}

// headers gives what a request logs in with, and adds an env or file key
// to sec. Its error is a LoginError, or a plain http refusal.
func (c *Connections) headers(d Def, cr *cred, sec *secrets) (http.Header, error) {
	h := http.Header{}
	key, from := "", ""
	switch d.Method {
	case "none":
		return h, nil
	case "env":
		key, from = strings.TrimSpace(os.Getenv(d.Env)), "the environment variable "+d.Env
	case "file":
		k, err := backend.ReadKeyFile(d.File)
		if err != nil {
			return nil, &backend.LoginError{Msg: err.Error()}
		}
		key, from = k, "the key file"
	default:
		switch {
		case cr == nil:
			return nil, &backend.LoginError{Msg: "not logged in"}
		case !cr.expires.IsZero() && time.Now().After(cr.expires):
			return nil, &backend.LoginError{Msg: "the token has expired"}
		}
		return cr.headers.Clone(), nil
	}
	switch {
	case key == "":
		return nil, &backend.LoginError{Msg: from + " holds no key"}
	case utf8.RuneCountInString(key) < minSecret:
		return nil, &backend.LoginError{Msg: fmt.Sprintf("the key in %s is shorter than %d characters", from, minSecret)}
	}
	if err := plainHTTP(d); err != nil {
		return nil, err
	}
	sec.strong, sec.wrapped = append(sec.strong, key), append(sec.wrapped, "Bearer "+key)
	h.Set("Authorization", "Bearer "+key)
	return h, nil
}

// after scrubs a request's error and keeps the state in step with its end,
// unless it was cancelled.
func (c *Connections) after(name string, d Def, cr *cred, sec secrets, err error, cancelled bool) error {
	if err = scrub(err, sec.errorFinder()); cancelled {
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
