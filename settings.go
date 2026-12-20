package bittle

import (
	"fmt"
	"strconv"
	"strings"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle/internal/shell"
	"github.com/desx/bittle/internal/store"
)

// Setting describes one setting. The tables below are the only place that
// names them: the trak schema, the defaults, the editor and the command line
// are all made from here.
type Setting struct {
	Key     string   `json:"key"` // group.name, or name
	Label   string   `json:"label"`
	Desc    string   `json:"desc"`
	Kind    string   `json:"kind"` // str, text, num or enum
	Words   []string `json:"words,omitempty"`
	Default string   `json:"default"`
	Unit    string   `json:"unit,omitempty"`
}

var onOff = []string{"on", "off"}

// sessionSettings apply to one session. The global defaults hold the same set.
var sessionSettings = []Setting{
	{Key: "backend", Label: "Backend", Desc: "The connected backend that answers", Kind: "str", Default: "fake"},
	{Key: "model", Label: "Model", Desc: "Empty: the backend's own choice", Kind: "str"},
	{Key: "effort", Label: "Effort", Desc: "Passed to the backend if set", Kind: "str"},
	{Key: "context", Label: "Run context", Desc: "Where the bash runs: hops joined by >, such as ssh:me@box > docker:dev", Kind: "str", Default: "local"},
	{Key: "workdir", Label: "Working directory", Desc: "Where scripts start. Empty: the home directory", Kind: "str"},
	{Key: "approval", Label: "Approval mode", Desc: "Each script waits for a person before it runs", Kind: "enum", Words: onOff, Default: "off"},
	{Key: "compact_at", Label: "Compact at", Desc: "Renew the context after a reply that brings it over this", Kind: "num", Default: "150000", Unit: "tokens"},
	{Key: "output.max", Label: "Output to the model", Desc: "The most output of one script the model is given", Kind: "num", Default: "20000", Unit: "bytes"},
	{Key: "output.watchdog", Label: "Output in watchdog turns", Desc: "The same, for check scripts", Kind: "num", Default: "1000", Unit: "bytes"},
	{Key: "output.keep", Label: "Output kept in the log", Desc: "The most output of one script stored here. All of it is in the session's harness folder", Kind: "num", Default: "1000000", Unit: "bytes"},
	{Key: "watchdog.w1", Label: "Watchdog level 1", Desc: "A script of this level is checked on after this long", Kind: "num", Default: "10", Unit: "s"},
	{Key: "watchdog.w2", Label: "Watchdog level 2", Kind: "num", Default: "30", Unit: "s"},
	{Key: "watchdog.w3", Label: "Watchdog level 3", Kind: "num", Default: "120", Unit: "s"},
	{Key: "watchdog.w4", Label: "Watchdog level 4", Kind: "num", Default: "240", Unit: "s"},
	{Key: "watchdog.check", Label: "Check limit", Desc: "A check script is killed after this long", Kind: "num", Default: "10", Unit: "s"},
	{Key: "audit", Label: "Audit tasks", Desc: "A completed task is audited in a fresh context", Kind: "enum", Words: onOff, Default: "off"},
	{Key: "audit_rounds", Label: "Audit rounds", Desc: "How often one task is audited at most", Kind: "num", Default: "3"},
	{Key: "retry.wait", Label: "Wait out trouble", Desc: "On a used-up quota or a lost connection, wait and try again", Kind: "enum", Words: onOff, Default: "off"},
	{Key: "retry.every", Label: "Try again every", Kind: "num", Default: "300", Unit: "s"},
	{Key: "allow.start", Label: "May start sessions", Desc: "The agent can start child sessions", Kind: "enum", Words: onOff, Default: "off"},
	{Key: "allow.search", Label: "May search sessions", Desc: "The agent can list, read and search other sessions", Kind: "enum", Words: onOff, Default: "off"},
	{Key: "children.max", Label: "Children", Desc: "The most child sessions at a time, hidden ones not counted", Kind: "num", Default: "4"},
	{Key: "children.depth", Label: "Depth of children", Desc: "1: children can't start their own", Kind: "num", Default: "1"},
	{Key: "limits.bad_replies", Label: "Bad replies in a row", Desc: "Stop after this many replies that can't be run", Kind: "num", Default: "5"},
	{Key: "limits.turns", Label: "Turns in one run", Desc: "Stop after this many turns without a message from you. 0: no limit", Kind: "num", Default: "0"},
	{Key: "pace.reply", Label: "Pace of replies", Desc: "Streams the reply of a test backend this slowly, to watch the live views. 0: full speed", Kind: "num", Default: "0", Unit: "characters/s"},
	{Key: "pace.bash", Label: "Pace of bash output", Desc: "Delivers script output this slowly, to watch the live views. 0: full speed", Kind: "num", Default: "0", Unit: "bytes/s"},
	{Key: "prompts.base", Label: "Base prompt", Desc: "Opens every model session", Kind: "text", Default: promptBase},
	{Key: "prompts.watchdog", Label: "Watchdog prompt", Kind: "text", Default: promptWatchdog},
	{Key: "prompts.timeout", Label: "Timeout prompt", Kind: "text", Default: promptTimeout},
	{Key: "prompts.compaction", Label: "Compaction prompt", Kind: "text", Default: promptCompaction},
	{Key: "prompts.audit", Label: "Audit prompt", Desc: "The first message of an audit session", Kind: "text", Default: promptAudit},
}

// globalSettings apply to the engine.
var globalSettings = []Setting{
	{Key: "bash", Label: "bash", Desc: "The program for local scripts", Kind: "str", Default: "bash"},
	{Key: "ssh", Label: "ssh", Desc: "The program for a first hop over SSH", Kind: "str", Default: "ssh"},
	{Key: "docker", Label: "docker", Desc: "The program for a first hop into a container", Kind: "str", Default: "docker"},
	{Key: "wsl", Label: "wsl", Desc: "The program for a first hop into a Linux distribution on Windows", Kind: "str", Default: "wsl.exe"},
	{Key: "remember", Label: "Remember answers", Desc: "A password or passphrase for a run context may be kept in this program's memory, when the person asks for it", Kind: "enum", Words: onOff, Default: "on"},
}

func findSetting(defs []Setting, key string) *Setting {
	for i := range defs {
		if defs[i].Key == key {
			return &defs[i]
		}
	}
	return nil
}

// check reports whether the value fits the setting.
func (d *Setting) check(v string) error {
	switch d.Kind {
	case "num":
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || !trakNum(v) {
			return fmt.Errorf("%s needs a number, not %q", d.Key, v)
		}
		if n < 0 {
			return fmt.Errorf("%s can't be negative", d.Key)
		}
	case "enum":
		for _, w := range d.Words {
			if v == w {
				return nil
			}
		}
		return fmt.Errorf("%s is one of %s, not %q", d.Key, strings.Join(d.Words, ", "), v)
	case "str":
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("%s is one line", d.Key)
		}
	}
	if d.Key == "context" {
		_, err := shell.ParseContext(v)
		return err
	}
	return nil
}

// trakNum narrows what ParseFloat takes to plain decimals: no hex, inf or
// leading dot.
func trakNum(v string) bool {
	if v == "" || v[0] < '0' && v[0] != '-' || v[0] > '9' {
		return false
	}
	return strings.Trim(v, "-0123456789.") == "" && !strings.HasSuffix(v, ".") && !(len(v) > 1 && v[0] == '0' && v[1] != '.')
}

// settingsType writes the schema's object type for a table.
func settingsType(name, desc string, defs []Setting) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\nobject %s {\n", desc, name)
	group := ""
	for _, d := range defs {
		g, leaf, ok := strings.Cut(d.Key, ".")
		if !ok {
			g, leaf = "", d.Key
		}
		if g != group {
			if group != "" {
				b.WriteString("  },\n")
			}
			if g != "" {
				fmt.Fprintf(&b, "  %s: {\n", g)
			}
			group = g
		}
		typ, def := d.Kind, trak.Quote(d.Default)
		switch d.Kind {
		case "num":
			def = d.Default
		case "enum":
			typ, def = "enum("+strings.Join(d.Words, ", ")+")", d.Default
		}
		desc := d.Desc
		if desc == "" {
			desc = d.Label
		}
		fmt.Fprintf(&b, "  # %s\n  %s: list(%s) = %s,\n", desc, leaf, typ, def)
	}
	if group != "" {
		b.WriteString("  },\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// values is a full set of settings, by key.
type values map[string]string

func (v values) num(key string) int64 { return store.ParseNum(v[key]) }
func (v values) on(key string) bool   { return v[key] == "on" }

// seconds reads a duration; fractions are allowed.
func (v values) seconds(key string) float64 {
	f, _ := strconv.ParseFloat(v[key], 64)
	return f
}

// readSettings reads every setting of a scope at one moment.
func readSettings(n store.Node, path string, defs []Setting) values {
	o := store.Obj(n, path)
	out := make(values, len(defs))
	for _, d := range defs {
		out[d.Key] = store.Text(o, d.Key)
	}
	return out
}

// scope returns the trak path and the table of a settings scope: defaults,
// global or a session id.
func (e *Engine) scope(name string) (path string, defs []Setting, err error) {
	switch name {
	case "defaults":
		return "defaults", sessionSettings, nil
	case "global":
		return "global", globalSettings, nil
	}
	p, err := e.sessionPath(name)
	if err != nil {
		return "", nil, fmt.Errorf("%q is not defaults, global or a session", name)
	}
	return p + ".settings", sessionSettings, nil
}

// SettingsAt returns a scope's settings and values as of version v (0: now).
func (e *Engine) SettingsAt(scope string, v uint64) ([]Setting, map[string]string, error) {
	path, defs, err := e.scope(scope)
	if err != nil {
		return nil, nil, err
	}
	view, err := e.at(v)
	if err != nil {
		return nil, nil, err
	}
	return defs, readSettings(view, path, defs), nil
}

// setSettings changes settings. Either all the values fit or none is written.
func (e *Engine) setSettings(scope string, set map[string]string) error {
	path, defs, err := e.scope(scope)
	if err != nil {
		return err
	}
	for k, v := range set {
		d := findSetting(defs, k)
		if d == nil {
			return fmt.Errorf("no setting %q", k)
		}
		if err := d.check(v); err != nil {
			return err
		}
		if k == "backend" && !e.backends.has(v) {
			return fmt.Errorf("no backend %q is connected", v)
		}
	}
	e.setMu.Lock()
	defer e.setMu.Unlock()
	defer func() {
		if n, err := e.sessionNumber(scope); err == nil {
			if s := e.live(n); s != nil {
				s.dropSettings()
			}
		}
		e.backends.poke() // whoever waits looks again
	}()
	now := readSettings(e.w.Latest(), path, defs)
	for _, d := range defs { // in table order
		if v, ok := set[d.Key]; ok && v != now[d.Key] {
			if _, err := e.w.Append(path+"."+d.Key, v); err != nil {
				return err
			}
		}
	}
	return nil
}
