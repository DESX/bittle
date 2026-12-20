// Package bittle is an engine for agents that work in bash: everything the
// model writes is run as a script, and everything it gets back is the output.
// It owns the loop, sessions, tasks, audits, run contexts and settings, and
// keeps all of it in one trak file. It has no UI; see the web package for the
// widgets and docs/INTERFACE.md for the whole interface.
package bittle

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/clock"
	"github.com/desx/bittle/internal/store"
)

// Version is the engine's version.
const Version = "0.1.0"

// Config is what an application decides. Every field has a default.
type Config struct {
	App       string            // shown in prompts and panels. Default "Bittle"
	Version   string            // the application's version
	File      string            // the trak file, created if missing. Default: DefaultFile(Prefix)
	Folder    string            // the harness folder's name. Default ".bittle"
	Prefix    string            // the command in a session's shell. Default "bittle"
	TimeScale float64           // every engine timer runs this many times faster. Default 1
	Defaults  map[string]string // replaces built-in default settings in a fresh file
	Kinds     []backend.Kind    // backend kinds besides the built-in ones; the same Name replaces a built-in
	Logf      func(format string, args ...any)
}

// DefaultFile is <user configuration folder>/<prefix>/<prefix>.trak.
func DefaultFile(prefix string) (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, prefix, prefix+".trak"), nil
}

var (
	validPrefix = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	validFolder = regexp.MustCompile(`^[A-Za-z0-9._-]*[A-Za-z0-9_-]$`)
)

// Complete fills in the defaults and checks the rest.
func (c *Config) Complete() error {
	if c.App == "" {
		c.App = "Bittle"
	}
	if c.Version == "" {
		c.Version = Version
	}
	if c.Prefix == "" {
		c.Prefix = "bittle"
	}
	if c.Folder == "" {
		c.Folder = ".bittle"
	}
	if c.TimeScale <= 0 {
		c.TimeScale = 1
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
	if !validPrefix.MatchString(c.Prefix) {
		return fmt.Errorf("the command prefix %q is not a command name", c.Prefix)
	}
	if !validFolder.MatchString(c.Folder) {
		return fmt.Errorf("the folder %q is not a plain folder name", c.Folder)
	}
	if c.File == "" {
		f, err := DefaultFile(c.Prefix)
		if err != nil {
			return err
		}
		c.File = f
	}
	return nil
}

// Engine runs the sessions of one trak file.
type Engine struct {
	cfg      Config
	w        *trak.Writer
	clock    *clock.Clock
	backends *backends
	asks     *asks

	ctx    context.Context // ends when the engine closes
	cancel context.CancelFunc
	wg     sync.WaitGroup // running sessions

	setMu sync.Mutex // one settings change at a time

	mu       sync.Mutex
	sessions map[int]*session
	closed   bool
	addrFile string

	subMu sync.Mutex
	subs  map[chan Event]bool

	indexes indexCache
}

// Open opens the trak file, or creates it, and starts the engine.
func Open(cfg Config) (*Engine, error) {
	if err := cfg.Complete(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(cfg.File), 0o700); err != nil {
		return nil, err
	}
	w, err := trak.OpenWriter(cfg.File, schemaText(), nil)
	if err != nil {
		return nil, err
	}
	e := &Engine{cfg: cfg, w: w, clock: clock.New(cfg.TimeScale), sessions: map[int]*session{}, subs: map[chan Event]bool{}}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	fail := func(err error) (*Engine, error) {
		e.cancel()
		w.Close()
		return nil, err
	}
	fresh := store.Len(w.Latest(), "opened") == 0
	if _, err := w.Append("opened", map[string]any{"app": cfg.App, "version": cfg.Version}); err != nil {
		return fail(err)
	}
	if fresh {
		if _, err := w.Append("backends", map[string]any{"name": "fake", "kind": "fake", "options": "", "state": "connected"}); err != nil {
			return fail(err)
		}
	}
	if e.backends, err = newBackends(e, cfg.Kinds); err != nil {
		return fail(err)
	}
	if e.asks, err = newAsks(e); err != nil {
		return fail(err)
	}
	if fresh && len(cfg.Defaults) > 0 {
		if err := e.setSettings("defaults", cfg.Defaults); err != nil {
			e.asks.close()
			return fail(fmt.Errorf("default settings: %w", err))
		}
	}
	if err := e.recover(); err != nil {
		e.asks.close()
		return fail(err)
	}
	return e, nil
}

// recover settles sessions that were at work when the last engine ended.
func (e *Engine) recover() error {
	list := store.List(e.w.Latest(), "sessions")
	if list == nil {
		return nil
	}
	type found struct{ path, state string }
	var busy []found
	err := list.RangeAll(0, list.Count(), func(_ uint64, item any) error { // hidden ones too
		o, _ := item.(*trak.Object)
		if st := store.LastValues(o, "state")["state"]; st != "" && st != "idle" {
			busy = append(busy, found{o.Path(), st})
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, f := range busy {
		if f.state == "auditing" {
			if t := store.Last(e.w.Latest(), f.path+".tasks"); t != nil && store.LastValues(t, "status")["state"] == "auditing" {
				if _, err := e.w.Append(t.Path()+".status", map[string]any{"state": "unaudited", "text": "The engine was closed during the audit."}); err != nil {
					return err
				}
			}
		}
		detail := "interrupted: the engine was closed"
		if f.state == "trouble" {
			detail = "the engine was closed while this waited"
		}
		if _, err := e.w.Append(f.path+".state", map[string]any{"state": "idle", "detail": detail}); err != nil {
			return err
		}
	}
	return nil
}

// Close stops every session and closes the file.
func (e *Engine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return trak.ErrClosed
	}
	e.closed = true
	all := make([]*session, 0, len(e.sessions))
	for _, s := range e.sessions {
		all = append(all, s)
	}
	addr := e.addrFile
	e.mu.Unlock()
	e.cancel()
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		e.logf("some sessions did not stop in time")
	}
	for _, s := range all {
		s.disconnect()
	}
	e.asks.close()
	if addr != "" {
		os.Remove(addr)
	}
	return e.w.Close()
}

// Config returns the configuration in use, with its defaults filled in.
func (e *Engine) Config() Config { return e.cfg }

func (e *Engine) logf(format string, args ...any) { e.cfg.Logf(format, args...) }

// Address is what the command line needs to reach a running engine.
type Address struct {
	URL   string `json:"url"`
	Token string `json:"token,omitempty"`
}

// SetAddr writes <File>.addr, where the command line finds this process. url
// is where web.Handler is mounted; token, if any, is sent as a bearer token.
func (e *Engine) SetAddr(url, token string) error {
	b, err := json.Marshal(Address{strings.TrimRight(url, "/"), token})
	if err != nil {
		return err
	}
	name := e.cfg.File + ".addr"
	os.Remove(name) // so that the mode below applies
	if err := os.WriteFile(name, b, 0o600); err != nil {
		return err
	}
	e.mu.Lock()
	e.addrFile = name
	e.mu.Unlock()
	return nil
}

// at returns the state as of version v; 0 means now.
func (e *Engine) at(v uint64) (*trak.View, error) {
	if v == 0 {
		return e.w.Latest(), nil
	}
	return e.w.At(min(v, e.w.Version()))
}

// Moment ties a version to its time.
type Moment struct {
	V      uint64    `json:"v"`
	Time   time.Time `json:"time"`
	Latest uint64    `json:"latest"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
}

// MomentOf describes version v (0: now).
func (e *Engine) MomentOf(v uint64) (Moment, error) {
	latest := e.w.Latest()
	m := Moment{V: latest.Version(), Time: latest.Time(), Latest: latest.Version(), Last: latest.Time()}
	first, err := e.w.At(1)
	if err != nil {
		return m, err
	}
	m.First = first.Time()
	if v > 0 && v < m.V {
		w, err := e.w.At(v)
		if err != nil {
			return m, err
		}
		m.V, m.Time = v, w.Time()
	}
	return m, nil
}

// MomentAt describes the state as of time t.
func (e *Engine) MomentAt(t time.Time) (Moment, error) {
	w, err := e.w.AsOf(t)
	if err != nil {
		return Moment{}, err
	}
	return e.MomentOf(max(w.Version(), 1))
}

// Appends follows everything written after a version.
func (e *Engine) Appends(after uint64) *trak.Subscription { return e.w.Subscribe("", after) }

// An Event is something that happened and is not in the trak file: the fields
// of docs/INTERFACE.md section 3.1, "type" included.
type Event map[string]any

// Subscribe follows the engine's events. A reader that falls far behind
// misses live events; if it misses any other, its channel is closed.
func (e *Engine) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 256)
	e.subMu.Lock()
	e.subs[ch] = true
	e.subMu.Unlock()
	return ch, func() {
		e.subMu.Lock()
		defer e.subMu.Unlock()
		if e.subs[ch] {
			delete(e.subs, ch)
			close(ch)
		}
	}
}

func (e *Engine) publish(ev Event) {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	for ch := range e.subs {
		select {
		case ch <- ev:
		default:
			if ev["type"] != "live" {
				delete(e.subs, ch)
				close(ch)
			}
		}
	}
}

// sessionNumber reads a session id such as s12.
func (e *Engine) sessionNumber(id string) (int, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "s"))
	if err != nil || n < 0 || !strings.HasPrefix(id, "s") {
		return 0, fmt.Errorf("%q is not a session id such as s12", id)
	}
	l := store.List(e.w.Latest(), "sessions")
	if l == nil || uint64(n) >= l.Count() {
		return 0, fmt.Errorf("there is no session %s", id)
	}
	return n, nil
}

func (e *Engine) sessionPath(id string) (string, error) {
	n, err := e.sessionNumber(id)
	if err != nil {
		return "", err
	}
	return "sessions." + strconv.Itoa(n), nil
}

// pathID turns a path such as sessions.12 into s12, "" if it is none.
func pathID(path string) string {
	if path == "" {
		return ""
	}
	return "s" + strconv.Itoa(store.Index(path))
}

// session returns the live side of a session, loading it on first use.
func (e *Engine) session(id string) (*session, error) {
	n, err := e.sessionNumber(id)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if s := e.sessions[n]; s != nil {
		return s, nil
	}
	if e.closed {
		return nil, trak.ErrClosed
	}
	s, err := loadSession(e, n)
	if err != nil {
		return nil, err
	}
	e.sessions[n] = s
	return s, nil
}

// live returns the live side of a session if it is loaded.
func (e *Engine) live(n int) *session {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sessions[n]
}

// newSession is what a session starts with.
type newSession struct {
	name, path string
	parent     *session
	audits     string            // the task's path, for an audit
	settings   map[string]string // changes to the defaults, or to the parent's settings
	notify     string            // as in the notify command
	message    string
	from       string // who wrote the message: user, session or harness
}

// startSession creates a session and sends its first message.
func (e *Engine) startSession(n newSession) (*session, error) {
	from := "defaults"
	if n.parent != nil {
		from = n.parent.path + ".settings" // same context, folder and backend
	}
	view := e.w.Latest()
	start := readSettings(view, from, sessionSettings)
	for k, v := range n.settings {
		d := findSetting(sessionSettings, k)
		if d == nil {
			return nil, fmt.Errorf("no setting %q", k)
		}
		if err := d.check(v); err != nil {
			return nil, err
		}
		start[k] = v
	}
	if !e.backends.has(start["backend"]) {
		return nil, fmt.Errorf("no backend %q is connected", start["backend"])
	}
	id := randomWord(4)
	folder := e.cfg.Folder + "/" + e.clock.Wall().Format("0102-1504") + "-" + id
	item := map[string]any{"depth": 0, "mark": randomWord(8)}
	path := n.path
	if p := n.parent; p != nil {
		item["parent"], item["depth"] = p.path, p.depth+1
		was := readSettings(view, p.path+".settings", sessionSettings)
		if start["context"] == was["context"] && start["workdir"] == was["workdir"] {
			folder = p.folder + "/children/" + id
		} else {
			folder += "-child-of-" + p.id
		}
		if path == "" {
			path = store.Text(view, p.path+".path")
		}
	}
	item["folder"] = folder
	if n.audits != "" {
		item["audits"] = n.audits
	}
	var notify map[string]any
	if n.notify != "" {
		var err error
		if notify, err = e.notifyItem(n.notify); err != nil {
			return nil, err
		}
	}
	a, err := e.w.Append("sessions", item)
	if err != nil {
		return nil, err
	}
	add := func(list string, v any) {
		if err == nil {
			_, err = e.w.Append(a.Path+"."+list, v)
		}
	}
	for _, d := range sessionSettings {
		if start[d.Key] != d.Default {
			add("settings."+d.Key, start[d.Key])
		}
	}
	name := n.name
	if name == "" {
		name = titleOf(n.message)
	}
	add("name", oneLine(name, 200))
	if path = cleanPath(path); path != "" {
		add("path", path)
	}
	if notify != nil {
		add("notify", notify)
	}
	add("state", map[string]any{"state": "idle"})
	if err != nil {
		return nil, err
	}
	s, err := e.session(pathID(a.Path))
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(n.message) != "" {
		src := ""
		if n.from == "session" && n.parent != nil {
			src = n.parent.path
		}
		err = s.send(message{from: n.from, source: src, text: n.message})
	}
	return s, err
}

// notifyItem reads who to notify: person, a session id, both joined by a
// comma, or none.
func (e *Engine) notifyItem(who string) (map[string]any, error) {
	item := map[string]any{"person": "off"}
	for _, w := range strings.Split(who, ",") {
		switch w = strings.TrimSpace(w); w {
		case "none", "":
		case "person":
			item["person"] = "on"
		default:
			p, err := e.sessionPath(w)
			if err != nil {
				return nil, err
			}
			item["session"] = p
		}
	}
	return item, nil
}

// notifyText is the other way round.
func notifyText(v map[string]string) string {
	var out []string
	if v["person"] == "on" {
		out = append(out, "person")
	}
	if v["session"] != "" {
		out = append(out, pathID(v["session"]))
	}
	return strings.Join(out, ",")
}

// randomWord makes a word that can't be guessed, without letters that look
// alike.
func randomWord(n int) string {
	const letters = "abcdefghjkmnpqrstuvwxyz23456789"
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the system has no randomness
	}
	for i := range b {
		b[i] = letters[int(b[i])%len(letters)]
	}
	return string(b)
}

// cleanPath gives a virtual folder one spelling.
func cleanPath(p string) string {
	var out []string
	for _, part := range strings.Split(oneLine(p, 500), "/") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return strings.Join(out, "/")
}

// oneLine makes text fit for a single-line value of at most max bytes.
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(strings.ToValidUTF8(s, "�")), " ")
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max-3], "") + "…"
	}
	return s
}

// titleOf names a session after its first message.
func titleOf(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return oneLine(line, 60)
		}
	}
	return "New session"
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var errStopped = errors.New("stopped")
