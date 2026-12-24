package bittle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/internal/store"
)

// backends holds the connected model backends and their logins. Credentials
// are only here, in memory.
type backends struct {
	e     *Engine
	kinds []backend.Kind

	mu    sync.Mutex
	conns map[string]*conn
	// changed is closed and replaced when a backend may work again: after a
	// login, or a change of its connection.
	changed chan struct{}
}

type conn struct {
	name    string
	kind    backend.Kind
	options map[string]string
	b       backend.Backend
	problem string // why it can't be used at all

	state   string // ready, login, expired or quota
	note    string
	expires time.Time
	in      bool // logged in
}

func newBackends(e *Engine, extra []backend.Kind) (*backends, error) {
	bs := &backends{e: e, kinds: backend.BuiltIn(), conns: map[string]*conn{}, changed: make(chan struct{})}
	for _, k := range extra {
		replaced := false
		for i := range bs.kinds {
			if bs.kinds[i].Name == k.Name {
				bs.kinds[i], replaced = k, true
			}
		}
		if !replaced {
			bs.kinds = append(bs.kinds, k)
		}
	}
	list := store.List(e.w.Latest(), "backends")
	if list == nil {
		return bs, nil
	}
	last := map[string]map[string]string{}
	err := list.Range(0, list.Len(), func(_ uint64, item any) error {
		if o, ok := item.(*trak.Object); ok {
			v := store.Values(o)
			last[v["name"]] = v
		}
		return nil
	})
	for name, v := range last {
		if v["state"] == "connected" {
			bs.conns[name] = bs.connect(name, v["kind"], parseOptions(v["options"]))
		}
	}
	return bs, err
}

func parseOptions(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			out[k] = v
		}
	}
	return out
}

func (bs *backends) kind(name string) *backend.Kind {
	for i := range bs.kinds {
		if bs.kinds[i].Name == name {
			return &bs.kinds[i]
		}
	}
	return nil
}

// connect builds a connection; one that can't work keeps its problem, so the
// person can see and change it.
func (bs *backends) connect(name, kind string, options map[string]string) *conn {
	c := &conn{name: name, options: options}
	k := bs.kind(kind)
	if k == nil {
		c.kind = backend.Kind{Name: kind, Label: kind}
		c.problem = fmt.Sprintf("this program has no backend kind %q", kind)
		return c
	}
	c.kind = *k
	full := map[string]string{}
	for _, f := range k.Options {
		full[f.Name] = f.Default
	}
	for n, v := range options {
		full[n] = v
	}
	b, err := k.New(bs.arg(name, full))
	if err != nil {
		c.problem = err.Error()
		return c
	}
	c.b = b
	return c
}

func (bs *backends) arg(name string, options map[string]string) backend.Conn {
	return backend.Conn{Name: name, Options: options, Clock: bs.e.clock, File: bs.e.cfg.File}
}

func (c *conn) needsLogin() bool {
	if n, ok := c.b.(backend.LoginNeeder); ok {
		return n.NeedsLogin()
	}
	return len(c.kind.Methods) > 0 && !c.in
}

// status gives the state to show. The caller holds bs.mu.
func (c *conn) status() (state, note string) {
	switch {
	case c.problem != "":
		return "broken", c.problem
	case c.state == "quota" && !c.expires.IsZero() && time.Now().After(c.expires):
		c.state, c.expires = "", time.Time{}
	}
	if c.state != "" {
		return c.state, c.note
	}
	if c.needsLogin() && !c.in {
		return "login", "not logged in"
	}
	return "ready", c.note
}

func (bs *backends) has(name string) bool {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	return bs.conns[name] != nil
}

// wait returns a channel that closes when a backend may work again.
func (bs *backends) wait() <-chan struct{} {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	return bs.changed
}

// poke wakes whoever waits for something to change.
func (bs *backends) poke() {
	bs.mu.Lock()
	close(bs.changed)
	bs.changed = make(chan struct{})
	bs.mu.Unlock()
}

// announce tells the page about a backend, and waiting sessions if it may
// work again.
func (bs *backends) announce(name string, wake bool) {
	bs.mu.Lock()
	state, note := "removed", ""
	if c := bs.conns[name]; c != nil {
		state, note = c.status()
	}
	bs.mu.Unlock()
	if wake {
		bs.poke()
	}
	bs.e.publish(Event{"type": "backend", "name": name, "state": state, "note": note})
}

// chat sends a request and keeps the backend's status up to date.
func (bs *backends) chat(ctx context.Context, name string, r backend.Request, onText func(string)) (backend.Reply, error) {
	bs.mu.Lock()
	c := bs.conns[name]
	bs.mu.Unlock()
	if c == nil {
		return backend.Reply{}, fmt.Errorf("no backend %q is connected", name)
	}
	if c.problem != "" {
		return backend.Reply{}, fmt.Errorf("backend %s: %s", name, c.problem)
	}
	reply, err := c.b.Chat(ctx, r, onText)
	var quota *backend.QuotaError
	var login *backend.LoginError
	bs.mu.Lock()
	was := c.state
	switch {
	case errors.As(err, &quota):
		c.state, c.note, c.expires = "quota", oneLine(quota.Error(), 300), quota.Until
	case errors.As(err, &login):
		c.state, c.note = "login", oneLine(login.Msg, 300)
		if c.in {
			c.state = "expired"
		}
		c.in = false
	case err == nil && c.state != "":
		c.state, c.note = "", ""
	case err != nil && ctx.Err() == nil:
		// Refused connections, unknown models and the like: it is not ready,
		// though it may work at the next try.
		c.state, c.note = "failing", oneLine(err.Error(), 300)
	}
	now, note := c.state, c.note
	bs.mu.Unlock()
	if now != was {
		if now == "expired" {
			bs.log(name, "", "expired", note, time.Time{})
		}
		bs.announce(name, false)
	}
	return reply, err
}

// log records a login event; never what was typed.
func (bs *backends) log(name, method, outcome, note string, expires time.Time) {
	v := map[string]any{"backend": name, "method": method, "outcome": outcome}
	if note != "" {
		v["note"] = oneLine(note, 300)
	}
	if !expires.IsZero() {
		v["expires"] = expires.UnixMilli()
	}
	if _, err := bs.e.w.Append("logins", v); err != nil {
		bs.e.logf("login log: %v", err)
	}
}

func (bs *backends) login(ctx context.Context, name, method string, values map[string]string) (string, error) {
	bs.mu.Lock()
	c := bs.conns[name]
	bs.mu.Unlock()
	if c == nil {
		return "", fmt.Errorf("no backend %q is connected", name)
	}
	if c.problem != "" {
		return "", errors.New(c.problem)
	}
	var m *backend.Method
	for i := range c.kind.Methods {
		if c.kind.Methods[i].Name == method {
			m = &c.kind.Methods[i]
		}
	}
	if m == nil {
		return "", fmt.Errorf("backend %s has no login method %q", name, method)
	}
	full := map[string]string{}
	for _, f := range m.Fields {
		v, ok := values[f.Name]
		if !ok || v == "" {
			v = f.Default
		}
		if v == "" && !f.Optional {
			return "", fmt.Errorf("%s is missing", f.Name)
		}
		full[f.Name] = v
	}
	cred, err := m.Do(ctx, bs.arg(name, c.options), full)
	if err != nil {
		bs.log(name, method, "failed", err.Error(), time.Time{})
		return "", err
	}
	c.b.SetCredential(&cred)
	bs.mu.Lock()
	c.in, c.state, c.note, c.expires = true, "", oneLine(cred.Note, 300), cred.Expires
	bs.mu.Unlock()
	bs.log(name, method, "ok", cred.Note, cred.Expires)
	bs.announce(name, true)
	return cred.Note, nil
}

func (bs *backends) logout(name string) error {
	bs.mu.Lock()
	c := bs.conns[name]
	if c == nil || c.b == nil {
		bs.mu.Unlock()
		return fmt.Errorf("no backend %q is connected", name)
	}
	c.in, c.state, c.note, c.expires = false, "", "", time.Time{}
	bs.mu.Unlock()
	c.b.SetCredential(nil)
	bs.log(name, "", "logged_out", "", time.Time{})
	bs.announce(name, false)
	return nil
}

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func (bs *backends) add(name, kind string, options map[string]string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("%q is not a backend name: use letters, digits, dots and dashes", name)
	}
	k := bs.kind(kind)
	if k == nil {
		return fmt.Errorf("no backend kind %q", kind)
	}
	var text strings.Builder
	for _, o := range sortedKeys(options) {
		known := false
		for _, f := range k.Options {
			known = known || f.Name == o
		}
		if !known {
			return fmt.Errorf("the kind %s has no option %q", kind, o)
		}
		fmt.Fprintf(&text, "%s=%s\n", o, oneLine(options[o], 2000))
	}
	c := bs.connect(name, kind, parseOptions(text.String()))
	if c.problem != "" {
		return errors.New(c.problem)
	}
	if _, err := bs.e.w.Append("backends", map[string]any{"name": name, "kind": kind, "options": text.String(), "state": "connected"}); err != nil {
		return err
	}
	bs.mu.Lock()
	bs.conns[name] = c
	bs.mu.Unlock()
	bs.announce(name, true)
	return nil
}

func (bs *backends) remove(name string) error {
	bs.mu.Lock()
	c := bs.conns[name]
	bs.mu.Unlock()
	if c == nil {
		return fmt.Errorf("no backend %q is connected", name)
	}
	if _, err := bs.e.w.Append("backends", map[string]any{"name": name, "kind": c.kind.Name, "options": "", "state": "removed"}); err != nil {
		return err
	}
	bs.mu.Lock()
	delete(bs.conns, name)
	bs.mu.Unlock()
	bs.announce(name, false)
	return nil
}

// BackendStatus describes a connection for the page and the command line.
type BackendStatus struct {
	Name    string            `json:"name"`
	Kind    string            `json:"kind"`
	Label   string            `json:"label"`
	State   string            `json:"state"` // ready, login, expired, quota, failing or broken
	Note    string            `json:"note"`
	Expires int64             `json:"expires,omitempty"` // ms since 1970
	Held    string            `json:"held,omitempty"`    // where the credential is kept
	Options map[string]string `json:"options"`
	Methods []MethodInfo      `json:"methods"`
	Default bool              `json:"default"`
}

// MethodInfo describes a login method.
type MethodInfo struct {
	Name   string          `json:"name"`
	Label  string          `json:"label"`
	Fields []backend.Field `json:"fields"`
}

// KindInfo describes a backend kind.
type KindInfo struct {
	Name    string          `json:"name"`
	Label   string          `json:"label"`
	Options []backend.Field `json:"options"`
	Methods []MethodInfo    `json:"methods"`
}

func methodInfo(ms []backend.Method) []MethodInfo {
	out := []MethodInfo{}
	for _, m := range ms {
		out = append(out, MethodInfo{m.Name, m.Label, m.Fields})
	}
	return out
}

// Backends lists the connected backends with their status.
func (e *Engine) Backends() []BackendStatus {
	def := store.Text(e.w.Latest(), "defaults.backend")
	host, _ := os.Hostname()
	e.backends.mu.Lock()
	defer e.backends.mu.Unlock()
	out := []BackendStatus{}
	for _, c := range e.backends.conns {
		s := BackendStatus{Name: c.name, Kind: c.kind.Name, Label: c.kind.Label, Options: c.options, Methods: methodInfo(c.kind.Methods), Default: c.name == def}
		s.State, s.Note = c.status()
		if !c.expires.IsZero() {
			s.Expires = c.expires.UnixMilli()
		}
		if c.in {
			s.Held = fmt.Sprintf("in the memory of %s on %s, until it exits", e.cfg.App, host)
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Kinds lists the backend kinds that can be connected.
func (e *Engine) Kinds() []KindInfo {
	out := []KindInfo{}
	for _, k := range e.backends.kinds {
		out = append(out, KindInfo{k.Name, k.Label, k.Options, methodInfo(k.Methods)})
	}
	return out
}
