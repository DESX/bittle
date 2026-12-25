// Package replay checks recorded sessions against the current kernel. The
// host records every event before the kernel gets it and the kernel's state
// after each change (host/record.go); the kernel is a pure step function. So
// each recorded step can be done again: restore the state before it, deliver
// its event to a new kernel.Machine, and compare the state after it, and what
// the kernel asked of the host, with the record. The first step of a session
// where they differ is reported, in words a person can read.
//
// The record does not hold every input of a step. What it lacks is found
// instead, by trying each value that could have been:
//
//   - whether a reply failed: a reply recorded as "failed" in the step says so;
//   - whether STOP, KILL and SET_WATCHDOG came from a watchdog program, and
//     SET_WATCHDOG's seconds: both, and the values the state after it shows;
//   - the answers to InboxEmpty and ContextFull: every sequence of them;
//   - pieces of a reply, which are not recorded but move the reply's timer:
//     the timer the state after the step shows, if a piece could have set it.
//
// A step passes if one such choice gives the recorded state and actions. The
// kernel's settings are not in the record either: Options.Settings gives them
// (docs/REPLAY.md says what to do about that, and when a difference is meant).
package replay

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/desx/bittle/host"
	"github.com/desx/bittle/kernel"
	trak "github.com/desx/trak/go"
)

// Options say what the record does not.
type Options struct {
	// Settings are the kernel's settings of session n (from 1); nil: the
	// host's defaults (Defaults).
	Settings func(session int) kernel.Settings
}

// Defaults are the kernel's settings for host's default Limits.
func Defaults() kernel.Settings { return FromLimits(host.Limits{}) }

// FromLimits are the kernel's settings for host Limits, as the host makes
// them (host/session.go, machine).
func FromLimits(l host.Limits) kernel.Settings {
	l = l.Defaults()
	ms := func(d time.Duration) int { return int(d / time.Millisecond) }
	return kernel.Settings{Grace: ms(l.Grace), Silence: ms(l.Silence), Retry: ms(l.Retry),
		WatchdogDefault: ms(l.Watchdog), WatchdogMin: ms(l.WatchdogMin), WatchdogMax: ms(l.WatchdogMax),
		WatchdogProgram: ms(l.Program)}
}

// Report is what File found.
type Report struct {
	File     string
	Sessions int
	Steps    int            // events replayed
	Kinds    map[string]int // events by kind
	Diffs    []*Diff        // the first difference of each session that has one
}

// Diff is a step where the current kernel decides otherwise than the record.
type Diff struct {
	File     string
	Session  int // from 1
	Step     int // the event, from 1
	Steps    int // events in the session
	Event    string
	Now      int // ms since 1970
	Before   kernel.State
	Recorded kernel.State
	Replayed kernel.State // of the choice of unrecorded inputs that came closest
	// What the kernel asked of the host in the step, as the record shows it
	// and as the replay did: prompt KIND, and the replies' uses.
	RecordedDid, ReplayedDid []string
	Why                      string // set if the step could not be replayed at all
}

// File replays every session of a record.
func File(path string, o Options) (*Report, error) {
	f, err := trak.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	v := f.Latest()
	l, err := v.List("sessions")
	if err != nil {
		return nil, err
	}
	r := &Report{File: path, Kinds: map[string]int{}}
	for n := 1; n <= int(l.Count()); n++ {
		set := Defaults()
		if o.Settings != nil {
			set = o.Settings(n)
		}
		steps, err := read(v, fmt.Sprintf("sessions.%d", n-1))
		if err != nil {
			return nil, fmt.Errorf("session %d: %w", n, err)
		}
		r.Sessions++
		r.Steps += len(steps)
		for _, s := range steps {
			r.Kinds[s.kind]++
		}
		if d := Session(steps, set); d != nil {
			d.File, d.Session = path, n
			r.Diffs = append(r.Diffs, d)
		}
	}
	return r, nil
}

// Step is one recorded event and what the record holds after it, until the
// next event.
type Step struct {
	kind    string
	now     int
	changed bool         // a kernel state was recorded after it
	after   kernel.State // the state after it
	did     []string     // prompts and replies recorded in it
}

// Session replays one session's steps, each from the recorded state before
// it, and returns the first difference, or nil.
func Session(steps []Step, set kernel.Settings) *Diff {
	var before kernel.State
	prevNow := 0
	for i, s := range steps {
		if d := check(before, prevNow, s, set); d != nil {
			d.Step, d.Steps = i+1, len(steps)
			return d
		}
		before, prevNow = s.after, s.now
	}
	return nil
}

// The record's items, as read here.
type kstate struct {
	Created              trak.Append `trak:",created"`
	Aborted              bool
	Inference            string
	InferenceTimeout     int  `trak:"inference_timeout"`
	RetryPending         bool `trak:"retry_pending"`
	OperationalRunning   bool `trak:"operational_running"`
	OperationalStartTime int  `trak:"operational_start_time"`
	OperationalTimeout   int  `trak:"operational_timeout"`
	OutputWaiting        bool `trak:"output_waiting"`
	StopRequested        bool `trak:"stop_requested"`
	WatchdogRunning      bool `trak:"watchdog_running"`
	WatchdogTimeout      int  `trak:"watchdog_timeout"`
	WatchdogChainStarted bool `trak:"watchdog_chain_started"`
	WatchdogNext         int  `trak:"watchdog_next"`
	WatchdogStop         bool `trak:"watchdog_stop"`
	WatchdogKill         bool `trak:"watchdog_kill"`
}

func (k kstate) state() kernel.State {
	st := kernel.State{Aborted: k.Aborted, InferenceTimeout: k.InferenceTimeout, RetryPending: k.RetryPending,
		OperationalRunning: k.OperationalRunning, OperationalStartTime: k.OperationalStartTime, OperationalTimeout: k.OperationalTimeout,
		OutputWaiting: k.OutputWaiting, StopRequested: k.StopRequested, WatchdogRunning: k.WatchdogRunning,
		WatchdogTimeout: k.WatchdogTimeout, WatchdogChainStarted: k.WatchdogChainStarted, WatchdogNextSeconds: k.WatchdogNext,
		WatchdogStop: k.WatchdogStop, WatchdogKill: k.WatchdogKill}
	for _, kind := range []kernel.Kind{kernel.None, kernel.Operational, kernel.Watchdog, kernel.Compaction} {
		if k.Inference == kind.String() {
			st.Inference = kind
		}
	}
	return st
}

type event struct {
	Created trak.Append `trak:",created"`
	Kind    string
	Now     int
}

type said struct {
	Created trak.Append `trak:",created"`
	Kind    string      // of a prompt
	Use     string      // of a reply
}

func all[T any](v *trak.View, path string) ([]T, error) {
	l, err := v.List(path)
	if err != nil {
		return nil, err
	}
	return trak.Items[T](l, 0, l.Len())
}

// read joins a session's events, kernel states, prompts and replies by
// version: each event owns what was recorded after it and before the next.
func read(v *trak.View, at string) ([]Step, error) {
	events, err := all[event](v, at+".events")
	if err != nil {
		return nil, err
	}
	states, err := all[kstate](v, at+".kernel")
	if err != nil {
		return nil, err
	}
	prompts, err := all[said](v, at+".prompts")
	if err != nil {
		return nil, err
	}
	replies, err := all[said](v, at+".replies")
	if err != nil {
		return nil, err
	}
	type item struct {
		version uint64
		did     string
		state   *kstate
	}
	var items []item
	for i := range states {
		items = append(items, item{version: states[i].Created.Version, state: &states[i]})
	}
	for _, p := range prompts {
		items = append(items, item{version: p.Created.Version, did: "prompt " + p.Kind})
	}
	for _, r := range replies {
		items = append(items, item{version: r.Created.Version, did: r.Use})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].version < items[j].version })

	steps := make([]Step, len(events))
	var st kernel.State
	j := 0
	for j < len(items) && (len(events) == 0 || items[j].version < events[0].Created.Version) {
		j++ // only an event's step records these
	}
	if j > 0 {
		return nil, fmt.Errorf("%d kernel states, prompts or replies are recorded before the first event", j)
	}
	for i, e := range events {
		end := ^uint64(0)
		if i+1 < len(events) {
			end = events[i+1].Created.Version
		}
		s := Step{kind: e.Kind, now: e.Now}
		for ; j < len(items) && items[j].version < end; j++ {
			if k := items[j].state; k != nil {
				if s.changed {
					return nil, fmt.Errorf("event %d (%s): two kernel states after it", i+1, e.Kind)
				}
				s.changed, st = true, k.state()
			} else {
				s.did = append(s.did, items[j].did)
			}
		}
		s.after = st
		steps[i] = s
	}
	return steps, nil
}

// The replay of one step.

// oracle is the host as the replay plays it: it answers the kernel's
// questions from a script, and notes what the kernel asked it to do.
type oracle struct {
	answers []bool
	asked   int
	did     []string
}

func (o *oracle) answer() bool {
	o.asked++
	if o.asked <= len(o.answers) {
		return o.answers[o.asked-1]
	}
	return false
}

func (o *oracle) Infer(kind kernel.Kind) { o.did = append(o.did, "prompt "+kind.String()) }
func (o *oracle) Resend()                {}
func (o *oracle) KillInference()         {}
func (o *oracle) NewContext(string)      { o.did = append(o.did, "notes") }
func (o *oracle) RunOperational(string)  { o.did = append(o.did, "run") }
func (o *oracle) RunWatchdog(string)     { o.did = append(o.did, "run") }
func (o *oracle) RunMonitor()            {}
func (o *oracle) NotRun(string)          { o.did = append(o.did, "not_run") }
func (o *oracle) KillOperational()       {}
func (o *oracle) KillWatchdog()          {}
func (o *oracle) InboxEmpty() bool       { return !o.answer() } // the usual answer first
func (o *oracle) ContextFull() bool      { return o.answer() }
func (o *oracle) Idle()                  {}
func (o *oracle) used() bool             { return len(o.uses()) > 0 }
func (o *oracle) uses() (u []string) {
	for _, d := range o.did {
		if !strings.HasPrefix(d, "prompt ") {
			u = append(u, d)
		}
	}
	return u
}

// input is one choice of what the record does not hold.
type input struct {
	before       kernel.State // with a piece's timer, maybe
	fromWatchdog bool
	seconds      int
	answers      []bool
}

const maxQuestions = 8

func check(before kernel.State, prevNow int, s Step, set kernel.Settings) *Diff {
	failed := false
	for _, d := range s.did {
		failed = failed || d == "failed"
	}
	befores := []kernel.State{before}
	if before.Inference != kernel.None && !before.RetryPending && before.InferenceTimeout != 0 {
		// A piece of the reply may have come since the last event.
		if t := s.after.InferenceTimeout; t > before.InferenceTimeout && t-set.Silence >= prevNow && t-set.Silence <= s.now {
			b := before
			b.InferenceTimeout = t
			befores = append(befores, b)
		}
	}
	froms := []bool{false}
	secondss := []int{0}
	switch s.kind {
	case "STOP", "KILL":
		froms = []bool{false, true}
	case "SET_WATCHDOG":
		froms = []bool{false, true}
		secondss = []int{s.after.WatchdogNextSeconds, s.after.OperationalTimeout - s.after.OperationalStartTime, 0}
	}
	var best *Diff
	bestScore := -1
	for _, b := range befores {
		for _, from := range froms {
			for _, sec := range secondss {
				// Every sequence of answers, shortest first, as far as the
				// kernel asks.
				queue := [][]bool{nil}
				for len(queue) > 0 {
					in := input{before: b, fromWatchdog: from, seconds: sec, answers: queue[0]}
					queue = queue[1:]
					got, o, why := replay(in, s, set, failed)
					if why != "" {
						return &Diff{Event: s.kind, Now: s.now, Before: before, Recorded: s.after, RecordedDid: s.did, Why: why}
					}
					if o.asked > len(in.answers) && len(in.answers) < maxQuestions {
						for _, a := range []bool{false, true} {
							queue = append(queue, append(append([]bool(nil), in.answers...), a))
						}
						continue
					}
					want := expected(o, s.kind, failed)
					score := differences(got, s.after) + didDiffer(want, s.did)
					if score == 0 {
						return nil
					}
					if best == nil || score < bestScore {
						bestScore = score
						best = &Diff{Event: s.kind, Now: s.now, Before: before, Recorded: s.after, Replayed: got,
							RecordedDid: s.did, ReplayedDid: want}
					}
				}
			}
		}
	}
	return best
}

// replay delivers the step's event to a new kernel in the state before it.
func replay(in input, s Step, set kernel.Settings, failed bool) (kernel.State, *oracle, string) {
	o := &oracle{answers: in.answers}
	m := kernel.NewMachine(set, o)
	m.Restore(in.before)
	now := s.now
	switch s.kind {
	case "INBOX":
		m.Inbox(now)
	case "ABORT":
		m.Abort(now)
	case "INFERENCE_DONE":
		m.InferenceDone("", failed, now)
	case "OPERATIONAL_DONE":
		m.OperationalDone(now)
	case "WATCHDOG_DONE":
		m.WatchdogDone(now)
	case "SET_WATCHDOG":
		m.SetWatchdog(in.seconds, in.fromWatchdog, now)
	case "STOP":
		m.Stop(in.fromWatchdog, now)
	case "KILL":
		m.Kill(in.fromWatchdog, now)
	case "INFERENCE_TIMEOUT", "OPERATIONAL_TIMEOUT", "WATCHDOG_TIMEOUT":
		// The host asks Expire, which takes the first timer due, in the
		// order the host named it by.
		if !m.Expire(now) {
			return m.State(), o, "no timer was due"
		}
	default:
		return m.State(), o, "an event this replay does not know"
	}
	return m.State(), o, ""
}

// expected is what the record would hold for what the kernel did: a reply
// the kernel did not use is recorded as failed or dropped.
func expected(o *oracle, kind string, failed bool) []string {
	want := append([]string(nil), o.did...)
	if kind == "INFERENCE_DONE" && !o.used() {
		if failed {
			want = append(want, "failed")
		} else {
			want = append(want, "dropped")
		}
	}
	return want
}

// didDiffer counts the actions that differ. The host may refuse a program
// the kernel ran: run and refused are the same decision of the kernel.
func didDiffer(want, got []string) int {
	norm := func(xs []string) []string {
		var out []string
		for _, x := range xs {
			if x == "refused" {
				x = "run"
			}
			out = append(out, x)
		}
		sort.Strings(out)
		return out
	}
	a, b := norm(want), norm(got)
	n := 0
	for len(a) > 0 || len(b) > 0 {
		switch {
		case len(a) == 0:
			n, b = n+1, b[1:]
		case len(b) == 0:
			n, a = n+1, a[1:]
		case a[0] == b[0]:
			a, b = a[1:], b[1:]
		case a[0] < b[0]:
			n, a = n+1, a[1:]
		default:
			n, b = n+1, b[1:]
		}
	}
	return n
}

// The differences, for a person.

type field struct {
	name string
	kind int // flag, time, duration, or kind
	get  func(kernel.State) any
}

const (
	flag = iota
	when
	length
	what
)

var fields = []field{
	{"aborted", flag, func(s kernel.State) any { return s.Aborted }},
	{"inference", what, func(s kernel.State) any { return s.Inference }},
	{"inference_timeout", when, func(s kernel.State) any { return s.InferenceTimeout }},
	{"retry_pending", flag, func(s kernel.State) any { return s.RetryPending }},
	{"operational_running", flag, func(s kernel.State) any { return s.OperationalRunning }},
	{"operational_start_time", when, func(s kernel.State) any { return s.OperationalStartTime }},
	{"operational_timeout", when, func(s kernel.State) any { return s.OperationalTimeout }},
	{"output_waiting", flag, func(s kernel.State) any { return s.OutputWaiting }},
	{"stop_requested", flag, func(s kernel.State) any { return s.StopRequested }},
	{"watchdog_running", flag, func(s kernel.State) any { return s.WatchdogRunning }},
	{"watchdog_timeout", when, func(s kernel.State) any { return s.WatchdogTimeout }},
	{"watchdog_chain_started", flag, func(s kernel.State) any { return s.WatchdogChainStarted }},
	{"watchdog_next", length, func(s kernel.State) any { return s.WatchdogNextSeconds }},
	{"watchdog_stop", flag, func(s kernel.State) any { return s.WatchdogStop }},
	{"watchdog_kill", flag, func(s kernel.State) any { return s.WatchdogKill }},
}

func differences(a, b kernel.State) int {
	n := 0
	for _, f := range fields {
		if f.get(a) != f.get(b) {
			n++
		}
	}
	return n
}

// show is a value as a person reads it: times from the step's now.
func show(f field, v any, now int) string {
	switch f.kind {
	case when:
		t := v.(int)
		if t == 0 {
			return "off"
		}
		return "now" + signed(t-now)
	case length:
		return seconds(v.(int))
	}
	return fmt.Sprint(v)
}

func seconds(ms int) string {
	return strconv.FormatFloat(float64(ms)/1000, 'f', -1, 64) + " s"
}

func signed(ms int) string {
	if ms < 0 {
		return " - " + seconds(-ms)
	}
	return " + " + seconds(ms)
}

// state is the fields that are set, one line.
func state(s kernel.State, now int) string {
	var parts []string
	for _, f := range fields {
		v := f.get(s)
		if v == false || v == 0 || v == kernel.None {
			continue
		}
		if f.kind == flag {
			parts = append(parts, f.name)
		} else {
			parts = append(parts, f.name+"="+show(f, v, now))
		}
	}
	if len(parts) == 0 {
		return "idle (nothing set)"
	}
	return strings.Join(parts, ", ")
}

func did(xs []string) string {
	if len(xs) == 0 {
		return "nothing"
	}
	return strings.Join(xs, ", ")
}

func (d *Diff) String() string {
	var b strings.Builder
	at := time.UnixMilli(int64(d.Now)).UTC().Format("2006-01-02 15:04:05.000")
	fmt.Fprintf(&b, "%s, session %d, step %d of %d: %s at %s\n", d.File, d.Session, d.Step, d.Steps, d.Event, at)
	fmt.Fprintf(&b, "  before:    %s\n", state(d.Before, d.Now))
	if d.Why != "" {
		fmt.Fprintf(&b, "  recorded:  %s\n  the replay could not deliver it: %s\n", state(d.Recorded, d.Now), d.Why)
		return b.String()
	}
	for _, f := range fields {
		r, p := f.get(d.Recorded), f.get(d.Replayed)
		if r != p {
			fmt.Fprintf(&b, "  %s: recorded %s, now %s\n", f.name, show(f, r, d.Now), show(f, p, d.Now))
		}
	}
	if didDiffer(d.ReplayedDid, d.RecordedDid) > 0 {
		fmt.Fprintf(&b, "  the host was asked: recorded %s, now %s\n", did(d.RecordedDid), did(d.ReplayedDid))
	}
	fmt.Fprintf(&b, "  recorded:  %s\n", state(d.Recorded, d.Now))
	fmt.Fprintf(&b, "  now:       %s\n", state(d.Replayed, d.Now))
	return b.String()
}

// Summary is one line on a whole file.
func (r *Report) Summary() string {
	if len(r.Diffs) == 0 {
		return fmt.Sprintf("%s: %d sessions, %d steps: the current kernel decides every step as recorded", r.File, r.Sessions, r.Steps)
	}
	return fmt.Sprintf("%s: %d sessions, %d steps: %d sessions differ", r.File, r.Sessions, r.Steps, len(r.Diffs))
}
