// Package settings keeps typed, named values in the host's record, in three
// scopes: the defaults for new sessions, each session's own, and the
// application's global ones. It supplies host.Options.Spec, built from those
// values with the model and runner constructors the application hands it.
// docs/ARCHITECTURE.md, section 4, is its contract.
package settings

import (
	"embed"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/desx/bittle/host"
	"github.com/desx/bittle/shell"
	trak "github.com/desx/trak/go"
)

// Widgets holds settings.js, the editor, new-session.js, the form, and
// settings.css, their look, which a page links after bittle.css, for
// widgets.Handler.
//
//go:embed settings.js new-session.js settings.css
var Widgets embed.FS

// Kind is a setting's type.
type Kind string

const (
	String   Kind = "string"   // one line
	Number   Kind = "number"   // within Min and Max; Integer for whole numbers
	Duration Kind = "duration" // such as 90s or 1h30m; Min and Max in seconds
	Bool     Kind = "bool"     // true or false
	Enum     Kind = "enum"     // one of Choices
	Context  Kind = "context"  // a run context: local, or hops such as ssh:me@box:22 > docker:dev > wsl:Ubuntu
)

// Setting declares one value. Its text form is what is kept and shown.
type Setting struct {
	Name    string   `json:"name"` // letters, digits and _
	Label   string   `json:"label"`
	Kind    Kind     `json:"kind"`
	Default string   `json:"default"` // must be valid
	Global  bool     `json:"global"`  // one value for the application; else a default each session may override
	Min     float64  `json:"min"`     // the least value of a Number or Duration: 0 unless set
	Max     float64  `json:"max"`     // the most; 0: no bound
	Integer bool     `json:"integer,omitempty"`
	Choices []string `json:"choices,omitempty"`
	Help    string   `json:"help,omitempty"`
}

var builtIn = []Setting{
	{Name: "model", Label: "Model", Kind: String, Help: "The model connection that answers; empty: the default, such as connections' first one that needs no login"},
	{Name: "run_context", Label: "Run context", Kind: Context, Default: "local", Help: "Where programs run: local, or hops joined by >, such as ssh:me@box:22 > docker:dev > wsl:Ubuntu"},
	{Name: "workdir", Label: "Working directory", Kind: String, Help: "Where programs start; empty: the home directory"},
	{Name: "compact_at", Label: "Compact at", Kind: Number, Integer: true, Default: "100000", Min: -1, Help: "Tokens of context before the conversation is replaced by the model's notes; -1: never"},
	{Name: "max_tokens", Label: "Reply cap", Kind: Number, Integer: true, Default: "0", Help: "The most tokens of one reply, passed to the model; 0: no cap"},
	{Name: "shown", Label: "Output shown", Kind: Number, Integer: true, Default: "8000", Min: 100, Max: 10e6, Help: "Bytes of a program's output the model is shown"},
	{Name: "fails", Label: "Failed requests", Kind: Number, Integer: true, Default: "5", Min: 1, Max: 1000, Help: "The session stops after this many failed requests in a row"},
	{Name: "same", Label: "Same program", Kind: Number, Integer: true, Default: "5", Min: 2, Max: 1000, Help: "The session stops after the same program this many times in a row"},
	{Name: "watchdog", Label: "First look", Kind: Duration, Default: "1m", Min: 1, Max: 86400, Help: "When a long program is first looked at"},
	{Name: "watchdog_min", Label: "Shortest look", Kind: Duration, Default: "5s", Min: 1, Max: 3600, Help: "The shortest wait before a look that the model may ask for"},
	{Name: "watchdog_max", Label: "Longest look", Kind: Duration, Default: "30m", Min: 10, Max: 7 * 86400, Help: "The longest wait before a look that the model may ask for"},
	{Name: "watchdog_program", Label: "Watchdog program", Kind: Duration, Default: "20s", Min: 1, Max: 600, Help: "How long a watchdog program may run"},
	{Name: "silence", Label: "Silence", Kind: Duration, Default: "2m", Min: 5, Max: 3600, Help: "A reply that sends nothing for this long has failed"},
	{Name: "retry", Label: "Retry after", Kind: Duration, Default: "10s", Min: 1, Max: 3600, Help: "The wait before a failed request is sent again"},
	{Name: "grace", Label: "Message grace", Kind: Duration, Default: "5s", Min: 0.1, Max: 600, Help: "How long a new message may wait for a running program before it is delivered"},
	{Name: "kill", Label: "Kill wait", Kind: Duration, Default: "10s", Min: 1, Max: 600, Help: "A killed request or program is reported ended after this"},
	{Name: "start", Label: "Start wait", Kind: Duration, Default: "3m", Min: 5, Max: 3600, Help: "A program the runner has not started after this is reported lost"},
	{Name: "bash", Label: "bash", Kind: String, Global: true, Help: "The bash for programs on this machine; empty: found by name"},
	{Name: "ssh", Label: "ssh", Kind: String, Global: true, Help: "The ssh for the SSH hops that run here; empty: ssh"},
	{Name: "docker", Label: "docker", Kind: String, Global: true, Help: "The docker for a first hop into a container; empty: docker"},
	{Name: "wsl", Label: "wsl", Kind: String, Global: true, Help: "The wsl for a first hop into WSL; empty: wsl.exe"},
}

// BuiltIn returns the built-in settings of these names, in this order, for
// the application to change (a default, bounds, help) and pass in
// Options.Settings; no names: all of them. Spec reads those it is given.
func BuiltIn(names ...string) []Setting {
	if len(names) == 0 {
		return slices.Clone(builtIn)
	}
	var out []Setting
	for _, n := range names {
		i := slices.IndexFunc(builtIn, func(d Setting) bool { return d.Name == n })
		if i < 0 {
			panic("settings: no built-in setting " + n)
		}
		out = append(out, builtIn[i])
	}
	return out
}

// RunContext is where a session's programs run, as the Runner gets it.
type RunContext struct {
	Session  int
	Hops     []shell.Hop    // run_context; none is this machine
	Workdir  string         // workdir
	Programs shell.Programs // bash, ssh, docker, wsl
}

// Shell is the default Runner: shell's, with a folder of its own for each
// session (.bittle/sN below the working directory).
func Shell(c RunContext) func(host.RunnerConfig) (host.Runner, error) {
	return shell.Runner(shell.Options{Hops: c.Hops, Workdir: c.Workdir, Programs: c.Programs, Folder: fmt.Sprintf(".bittle/s%d", c.Session)})
}

// Options are what settings needs from the application.
type Options struct {
	Settings []Setting // BuiltIn's and its own
	// Model gives the model of a connection's name, such as
	// (*connections.Connections).Model. It runs on the host's loop, so it
	// must be quick; it is also asked at set time, to check a name.
	Model func(name string) (host.Model, error)
	// Runner makes a session's runner, on the loop: it must only build it.
	// nil: Shell.
	Runner func(RunContext) func(host.RunnerConfig) (host.Runner, error)
}

// change is one item of the record's settings list.
type change struct {
	Scope   string `trak:"scope"`
	Session int    `trak:"session"`
	Name    string `trak:"name"`
	Value   string `trak:"value"`
	Reset   bool   `trak:"reset"`
}

const root = `  settings: list(settings_change), # settings: each value set or reset, the latest wins
`
const types = `
# A setting's value, set or reset to its default, in one scope.
object settings_change {
  scope: enum(global, defaults, session),
  session: num = 0,               # for scope session: its number, from 1
  name: str,
  value: text = "",
  reset: bool = false,
}
`

// Settings holds every value in memory, as the record has them.
type Settings struct {
	o      Options
	h      *host.Host
	defs   []Setting
	byName map[string]*Setting
	write  sync.Mutex // one change at a time, so the record and memory agree
	start  sync.Mutex // one Start at a time

	mu       sync.Mutex
	global   map[string]string
	defaults map[string]string
	own      map[int]map[string]string // by session number
	top      int                       // the highest session Spec has seen
	pending  map[string]string         // the own values of the session being started
	adopted  int                       // the session that took them
}

var name = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Open reads the values from ho.File, then opens the host with Spec and the
// module's lists added to ho. ho.Spec must be nil.
func Open(o Options, ho host.Options) (*Settings, *host.Host, error) {
	if o.Model == nil || ho.Spec != nil {
		return nil, nil, errors.New("settings: Options needs Model, and host.Options no Spec")
	}
	if o.Runner == nil {
		o.Runner = Shell
	}
	s := &Settings{o: o, defs: make([]Setting, 0, len(o.Settings)), byName: map[string]*Setting{}, // byName points into defs, which never grows past this
		global: map[string]string{}, defaults: map[string]string{}, own: map[int]map[string]string{}}
	for _, d := range o.Settings {
		b := slices.IndexFunc(builtIn, func(x Setting) bool { return x.Name == d.Name })
		switch {
		case !name.MatchString(d.Name) || s.byName[d.Name] != nil:
			return nil, nil, fmt.Errorf("settings: %q is not a name, or twice", d.Name)
		case b >= 0 && (builtIn[b].Kind != d.Kind || builtIn[b].Global != d.Global):
			return nil, nil, fmt.Errorf("settings: the built-in %s keeps its kind and scope", d.Name)
		}
		s.defs = append(s.defs, d)
		s.byName[d.Name] = &s.defs[len(s.defs)-1]
	}
	for i := range s.defs {
		d := &s.defs[i]
		v, err := s.valid(d, d.Default)
		if err != nil {
			return nil, nil, fmt.Errorf("settings: the default of %w", err)
		}
		d.Default = v
	}
	if err := s.load(ho.File, ho.Logf); err != nil {
		return nil, nil, err
	}
	ho.Spec = s.Spec
	ho.Modules = append(ho.Modules, host.Module{Name: "settings", Root: root, Types: types})
	h, err := host.Open(ho)
	if err != nil {
		return nil, nil, err
	}
	s.h = h
	return s, h, nil
}

// load reads the record's changes, before the host opens the file, since
// the host asks Spec of every session as it opens. A value that is no
// longer valid, or of a setting no longer declared, is left out.
func (s *Settings) load(file string, logf func(string, ...any)) error {
	f, err := trak.Open(file)
	if err != nil {
		// None yet, or the file's first lines were cut by a crash as it was
		// made, which the host repairs; a file damaged anywhere else the
		// host refuses too.
		return nil
	}
	defer f.Close()
	if d := f.Damage(); d != nil && logf != nil {
		logf("settings: %s is damaged, so only its first part is read: %v", file, d)
	}
	if f.Schema().Field("settings") == nil {
		return nil // a file from before settings
	}
	l, err := f.Latest().List("settings")
	if err != nil {
		return err
	}
	xs, err := trak.Items[change](l, 0, l.Len())
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	for _, c := range xs {
		d := s.byName[c.Name]
		if d == nil || d.Global != (c.Scope == "global") {
			continue
		}
		if !c.Reset {
			if _, err := s.check(d, c.Value); err != nil {
				if logf != nil {
					logf("settings: %s of %s %d is left out: %v", c.Name, c.Scope, c.Session, err)
				}
				continue
			}
		}
		s.keep(c)
	}
	return nil
}

// keep puts a change in memory. s.mu is held, or nobody else runs yet.
func (s *Settings) keep(c change) {
	m := map[string]map[string]string{"global": s.global, "defaults": s.defaults}[c.Scope]
	if c.Scope == "session" {
		if m = s.own[c.Session]; m == nil {
			m = map[string]string{}
			s.own[c.Session] = m
		}
	}
	if c.Reset {
		delete(m, c.Name)
	} else {
		m[c.Name] = c.Value
	}
}

// valid is check, and for the model also that Model takes the name.
func (s *Settings) valid(d *Setting, v string) (string, error) {
	v, err := s.check(d, v)
	if err == nil && d.Name == "model" {
		if _, merr := s.o.Model(v); merr != nil {
			err = fmt.Errorf("model: %w", merr)
		}
	}
	return v, err
}

// check validates a value of d and returns its text form.
func (s *Settings) check(d *Setting, v string) (string, error) {
	v = strings.TrimSpace(v)
	bad := func(format string, a ...any) (string, error) {
		return "", fmt.Errorf("%s: %s", d.Name, fmt.Sprintf(format, a...))
	}
	bounds := func(f float64, show func(float64) string) (string, error) {
		if f < d.Min {
			return bad("%s is below the least, %s", show(f), show(d.Min))
		}
		if d.Max != 0 && f > d.Max {
			return bad("%s is above the most, %s", show(f), show(d.Max))
		}
		return "", nil
	}
	switch d.Kind {
	case String:
		if len(v) > 4096 || !utf8.ValidString(v) || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return bad("one line of at most 4096 bytes")
		}
	case Number:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return bad("%q is not a number", v)
		}
		if d.Integer && f != math.Trunc(f) {
			return bad("%q is not a whole number", v)
		}
		if _, err := bounds(f, func(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }); err != nil {
			return "", err
		}
		v = strconv.FormatFloat(f, 'f', -1, 64)
	case Duration:
		t, err := time.ParseDuration(v)
		if err != nil {
			return bad("%q is not a duration such as 90s, 5m or 1h30m", v)
		}
		show := func(f float64) string { return time.Duration(f * float64(time.Second)).String() }
		if _, err := bounds(t.Seconds(), show); err != nil {
			return "", err
		}
		v = t.String()
	case Bool:
		b, err := strconv.ParseBool(v)
		if err != nil {
			return bad("%q is not true or false", v)
		}
		v = strconv.FormatBool(b)
	case Enum:
		if !slices.Contains(d.Choices, v) {
			return bad("%q is not one of %s", v, strings.Join(d.Choices, ", "))
		}
	case Context:
		hops, err := shell.ParseContext(v)
		if err != nil {
			return bad("%v", err)
		}
		v = Format(hops)
	default:
		return bad("no kind %q", d.Kind)
	}
	return v, nil
}

// Format writes hops as a run context's text: "local" for none.
func Format(hops []shell.Hop) string {
	if len(hops) == 0 {
		return "local"
	}
	parts := make([]string, len(hops))
	for i, h := range hops {
		parts[i] = h.Kind + ":" + h.Target
		if h.Port != "" {
			parts[i] += ":" + h.Port
		}
	}
	return strings.Join(parts, " > ")
}

// Values are the values of every setting as they resolve for one session,
// by name, in their text form: its own, else the defaults', else the
// declared default; the global ones as they are.
type Values map[string]string

func (v Values) Number(name string) float64 { f, _ := strconv.ParseFloat(v[name], 64); return f }
func (v Values) Duration(name string) time.Duration {
	d, _ := time.ParseDuration(v[name])
	return d
}
func (v Values) Bool(name string) bool { return v[name] == "true" }
func (v Values) Hops(name string) []shell.Hop {
	h, _ := shell.ParseContext(v[name])
	return h
}

// Values resolves every setting for session n; 0 is a new session's.
func (s *Settings) Values(n int) Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.values(n)
}

func (s *Settings) values(n int) Values {
	out := make(Values, len(s.defs))
	for _, d := range s.defs {
		v, ok := s.global[d.Name]
		if !d.Global {
			if v, ok = s.own[n][d.Name]; !ok {
				v, ok = s.defaults[d.Name]
			}
		}
		if !ok {
			v = d.Default
		}
		out[d.Name] = v
	}
	return out
}

// Spec is host.Options.Spec: the session's model, runner and limits, from
// memory only. A new session takes the values Start was given, and records
// them in the record group of the host's Start, with the session itself, so
// that a crash keeps both or neither.
func (s *Settings) Spec(sess *host.Session) (host.Spec, error) {
	n := sess.Number()
	s.mu.Lock()
	top, pending, adopted := s.top, s.pending, s.adopted
	var took map[string]string
	if n > s.top {
		s.top = n
		if s.pending != nil {
			took = s.pending
			s.own[n], s.pending, s.adopted = took, nil, n
		}
	}
	v := s.values(n)
	s.mu.Unlock()
	undo := func() { // the session is not started: Start's values wait for the next
		s.mu.Lock()
		defer s.mu.Unlock()
		if took != nil && s.adopted == n {
			delete(s.own, n)
			s.top, s.pending, s.adopted = top, pending, adopted
		}
	}
	m, err := s.o.Model(v["model"])
	if err != nil {
		undo()
		return host.Spec{}, fmt.Errorf("model %q: %w", v["model"], err)
	}
	if len(took) > 0 {
		// On the loop, in the task of the host's Start: these items go in
		// its group, and their events come once it is written.
		if _, err := s.h.Append("settings", ownItems(n, took)...); err != nil {
			undo()
			return host.Spec{}, fmt.Errorf("settings: %w", err)
		}
	}
	run := RunContext{Session: n, Hops: v.Hops("run_context"), Workdir: v["workdir"],
		Programs: shell.Programs{Bash: v["bash"], SSH: v["ssh"], Docker: v["docker"], WSL: v["wsl"]}}
	return host.Spec{Model: m, Runner: s.o.Runner(run), Limits: host.Limits{
		Grace: v.Duration("grace"), Silence: v.Duration("silence"), Retry: v.Duration("retry"),
		Watchdog: v.Duration("watchdog"), WatchdogMin: v.Duration("watchdog_min"), WatchdogMax: v.Duration("watchdog_max"),
		Program: v.Duration("watchdog_program"), Context: int(v.Number("compact_at")), MaxTokens: int(v.Number("max_tokens")),
		Shown: int(v.Number("shown")), Fails: int(v.Number("fails")), Same: int(v.Number("same")),
		Kill: v.Duration("kill"), Start: v.Duration("start"),
	}}, nil
}

// Set changes a value: scope is "global", "defaults" or "session", with
// session its number. An invalid value is refused and nothing changes. The
// sessions it reaches are reconfigured. Not from a host hook.
func (s *Settings) Set(scope string, session int, name, value string) error {
	return s.change(change{Scope: scope, Session: session, Name: name, Value: value})
}

// Reset takes a scope's own value away: a session's falls back to the
// defaults, a default or a global value to the declared default.
func (s *Settings) Reset(scope string, session int, name string) error {
	return s.change(change{Scope: scope, Session: session, Name: name, Reset: true})
}

func (s *Settings) change(c change) error {
	d, err := s.target(c.Scope, c.Session, c.Name)
	if err != nil {
		return err
	}
	if !c.Reset {
		if c.Value, err = s.valid(d, c.Value); err != nil {
			return err
		}
	}
	if c.Scope != "session" {
		c.Session = 0
	}
	s.write.Lock()
	defer s.write.Unlock()
	keep := func() { // on the host's loop, before the change's event is told
		s.mu.Lock()
		s.keep(c)
		s.mu.Unlock()
	}
	if _, err := s.h.AppendThen("settings", keep, c); err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	for _, x := range s.h.Sessions() {
		if c.Scope == "global" || x.Number() == c.Session || c.Scope == "defaults" && !s.overrides(x.Number(), c.Name) {
			x.Reconfigure()
		}
	}
	return nil
}

func (s *Settings) overrides(n int, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.own[n][name]
	return ok
}

// target finds the setting a change is for, and checks its scope.
func (s *Settings) target(scope string, n int, name string) (*Setting, error) {
	d := s.byName[name]
	switch {
	case d == nil:
		return nil, fmt.Errorf("no setting %q", name)
	case scope != "global" && scope != "defaults" && scope != "session":
		return nil, fmt.Errorf("the scope %q is not global, defaults or session", scope)
	case d.Global != (scope == "global"):
		return nil, fmt.Errorf("%s is %s", name, map[bool]string{true: "global", false: "set in defaults or a session"}[d.Global])
	case scope == "session" && s.h.Session(n) == nil:
		return nil, fmt.Errorf("no session %d", n)
	}
	return d, nil
}

// Start starts a session with its own values: those that differ from the
// defaults. They are checked first, and its first Spec has them. They are
// recorded in the group that records the session, through Spec.
func (s *Settings) Start(name string, values map[string]string) (*host.Session, error) {
	base := s.Values(0)
	own := map[string]string{}
	for k, v := range values {
		d := s.byName[k]
		if d == nil || d.Global {
			return nil, fmt.Errorf("no setting %q for a session", k)
		}
		v, err := s.valid(d, v)
		if err != nil {
			return nil, err
		}
		if v != base[k] {
			own[k] = v
		}
	}
	s.start.Lock()
	defer s.start.Unlock()
	s.mu.Lock()
	s.pending, s.adopted = own, 0
	s.mu.Unlock()
	sess, err := s.h.Start(name)
	s.mu.Lock()
	s.pending = nil
	took := s.adopted
	var wrong map[string]string
	if took != 0 {
		wrong = s.own[took]
	}
	s.mu.Unlock()
	if err != nil {
		if took != 0 && s.h.Session(took) == nil { // its group was not written
			s.mu.Lock()
			delete(s.own, took)
			s.mu.Unlock()
		}
		return nil, err
	}
	if took == sess.Number() {
		return sess, nil
	}
	// Rare: a session started elsewhere at the same time took the values, or
	// none did (a session number used again after its group was refused).
	// The record is put right in one group, and memory once it is written.
	var items []any
	if took != 0 && s.h.Session(took) != nil {
		for _, k := range sortedKeys(wrong) {
			items = append(items, change{Scope: "session", Session: took, Name: k, Reset: true})
		}
	}
	items = append(items, ownItems(sess.Number(), own)...)
	fix := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if took != 0 {
			delete(s.own, took)
		}
		s.own[sess.Number()] = own
	}
	s.write.Lock()
	defer s.write.Unlock()
	if len(items) == 0 {
		fix()
	} else if _, err := s.h.AppendThen("settings", fix, items...); err != nil { // one group: all of them or none
		return sess, fmt.Errorf("settings: %w", err)
	}
	if x := s.h.Session(took); x != nil {
		x.Reconfigure()
	}
	sess.Reconfigure()
	return sess, nil
}

// ownItems are the record's items for session n's own values, by name.
func ownItems(n int, own map[string]string) []any {
	items := []any{}
	for _, k := range sortedKeys(own) {
		items = append(items, change{Scope: "session", Session: n, Name: k, Value: own[k]})
	}
	return items
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
