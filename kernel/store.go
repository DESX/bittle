//go:build unix

package kernel

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"

	trak "github.com/desx/trak/go"
)

// The record. docs/MIN_SCHEMA.md explains it.
const schema = `# Sessions of the minimal harness: what the kernel was told, what it decided, and every text.

root harness {
  sessions: list(session),
}

object session {
  name: str,
  events: list(event),            # every event the kernel got
  kernel: list(kernel),           # its state after the event; the last one is the current state
  inbox: list(message),
  notes: list(text),              # lines from the harness to the model
  prompts: list(prompt),
  replies: list(reply),
  programs: list(program),
  looked: list(num),              # the user left the session at this version of the file
}

object event {
  kind: enum(INBOX, ABORT, INFERENCE_DONE, INFERENCE_TIMEOUT, INFERENCE_PET, OPERATIONAL_DONE, OPERATIONAL_TIMEOUT, WATCHDOG_DONE, WATCHDOG_TIMEOUT, SET_WATCHDOG, STOP, KILL),
  now: num,                       # the second the kernel was told
  failed: opt(enum(no, yes)),
  seconds: opt(num),
  from_watchdog: opt(enum(no, yes)),
}

# The Session struct of kernel.go, field by field. Times are absolute seconds, 0 is off.
object kernel {
  aborted: enum(no, yes),
  inference: enum(none, operational, watchdog, compaction),
  inference_timeout: num,
  retry_pending: enum(no, yes),
  operational_running: enum(no, yes),
  operational_start_time: num,
  operational_timeout: num,
  output_waiting: enum(no, yes),
  stop_requested: enum(no, yes),
  watchdog_running: enum(no, yes),
  watchdog_timeout: num,
  watchdog_chain_started: enum(no, yes),
  watchdog_next_seconds: num,
  watchdog_stop: enum(no, yes),
  watchdog_kill: enum(no, yes),
}

object message {
  source: str,                    # user, or which callback
  text: text,
}

# What was new to the model. The system prompt and the answered prompts before it go along.
object prompt {
  kind: enum(operational, watchdog, compaction),
  messages: enum(no, yes),        # it holds a message nobody has answered yet
  text: text,
}

object reply {
  prompt: num,                    # the prompt it answers
  use: enum(run, not_run, notes, dropped, failed),
  tokens: num,                    # context size
  text: text,                     # the reply, or for failed the reason
}

object program {
  kind: enum(job, watchdog, monitor),
  text: text,
  output: str,                    # the file with its full output
  group: num,                     # its process group
  end: list(end),
}

object end {
  how: str,
  seconds: num,
  bytes: num,                     # of output
}
`

var (
	eventNames = []string{"INBOX", "ABORT", "INFERENCE_DONE", "INFERENCE_TIMEOUT", "INFERENCE_PET", "OPERATIONAL_DONE",
		"OPERATIONAL_TIMEOUT", "WATCHDOG_DONE", "WATCHDOG_TIMEOUT", "SET_WATCHDOG", "STOP", "KILL"}
	kindNames = []string{"none", "operational", "watchdog", "compaction"}
)

func yes(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func numbers(k *Session) map[string]*int {
	return map[string]*int{
		"inference_timeout": &k.inference_timeout, "operational_start_time": &k.operational_start_time,
		"operational_timeout": &k.operational_timeout, "watchdog_timeout": &k.watchdog_timeout,
		"watchdog_next_seconds": &k.watchdog_next_seconds,
	}
}

func flags(k *Session) map[string]*bool {
	return map[string]*bool{
		"aborted": &k.aborted, "retry_pending": &k.retry_pending, "operational_running": &k.operational_running,
		"output_waiting": &k.output_waiting, "stop_requested": &k.stop_requested, "watchdog_running": &k.watchdog_running,
		"watchdog_chain_started": &k.watchdog_chain_started, "watchdog_stop": &k.watchdog_stop, "watchdog_kill": &k.watchdog_kill,
	}
}

func (s *session) path() string { return fmt.Sprintf("sessions.%d", s.n-1) }

// append records one item. A harness that can't record stops.
func (h *harness) append(s *session, list string, v any) {
	switch t := v.(type) {
	case string:
		v = h.scrub(t)
	case map[string]any:
		for k, x := range t {
			if text, ok := x.(string); ok {
				t[k] = h.scrub(text)
			}
		}
	}
	if _, err := h.file.Append(s.path()+"."+list, v); err != nil && !h.quit {
		fmt.Fprintf(os.Stderr, "\ncan't record %s: %v\n", list, err)
		h.quit, h.code = true, 1
	}
}

func (h *harness) recordEvent(s *session, e Event, now int) {
	v := map[string]any{"kind": eventNames[e.kind], "now": now}
	switch e.kind {
	case INFERENCE_DONE:
		v["failed"] = yes(e.failed)
	case SET_WATCHDOG:
		v["seconds"] = e.seconds
		fallthrough
	case STOP, KILL:
		v["from_watchdog"] = yes(e.from_watchdog)
	}
	h.append(s, "events", v)
}

// recordState records the kernel's state, if the event changed it.
func (h *harness) recordState(s *session) {
	k := s.kernel
	k.host = nil
	if k == s.seen {
		return
	}
	s.seen = k
	v := map[string]any{"inference": kindNames[k.inference]}
	for name, p := range numbers(&k) {
		v[name] = *p
	}
	for name, p := range flags(&k) {
		v[name] = yes(*p)
	}
	h.append(s, "kernel", v)
}

func (h *harness) recordReply(s *session, use, text string) {
	h.append(s, "replies", map[string]any{"prompt": s.prompts - 1, "use": use, "tokens": s.tokens, "text": text})
}

func (h *harness) recordEnd(s *session, n int, how string, seconds int, size int64) {
	h.append(s, fmt.Sprintf("programs.%d.end", n-1), map[string]any{"how": strings.ReplaceAll(how, "\n", " "), "seconds": seconds, "bytes": size})
}

// Reading it back.

type item struct {
	values  map[string]string
	version uint64
}

func (i item) num(name string) int { n, _ := strconv.Atoi(i.values[name]); return n }

// items reads a list of objects from item number lo on.
func items(v *trak.View, path string, lo uint64) ([]item, error) {
	l, err := v.List(path)
	if err != nil {
		return nil, err
	}
	var out []item
	err = l.RangeAll(lo, l.Count(), func(_ uint64, x any) error {
		var it item
		var a trak.Append
		var err error
		switch x := x.(type) {
		case *trak.Object:
			if it.values, err = x.Values(); err == nil {
				a, err = x.Created()
			}
		case trak.Leaf:
			it.values = map[string]string{"": x.String()}
			a, err = x.Created()
		}
		it.version = a.Version
		out = append(out, it)
		return err
	})
	return out, err
}

func last(v *trak.View, path string) (item, error) {
	l, err := v.List(path)
	if err != nil || l.Count() == 0 {
		return item{}, err
	}
	got, err := items(v, path, l.Count()-1)
	if err != nil {
		return item{}, err
	}
	return got[0], nil
}

// load builds the sessions again from the file. What was running is dealt
// with by recover, once the loop can take its events.
func (h *harness) load() error {
	v := h.file.Latest()
	list, err := v.List("sessions")
	if err != nil {
		return err
	}
	for n := uint64(0); n < list.Count(); n++ {
		name, err := v.Text(fmt.Sprintf("sessions.%d.name", n))
		if err != nil {
			return err
		}
		s := h.session(name)
		if err := s.load(v); err != nil {
			return fmt.Errorf("session %s: %w", name, err)
		}
	}
	return nil
}

func (s *session) load(v *trak.View) error {
	at := s.path()
	state, err := last(v, at+".kernel")
	if err != nil {
		return err
	}
	if state.values != nil {
		k := &s.kernel
		for i, name := range kindNames {
			if state.values["inference"] == name {
				k.inference = i
			}
		}
		for name, p := range numbers(k) {
			*p = state.num(name)
		}
		for name, p := range flags(k) {
			*p = state.values[name] == "yes"
		}
	}
	s.seen = s.kernel
	s.seen.host = nil

	event, err := last(v, at+".events")
	if err != nil {
		return err
	}
	s.h.base = max(s.h.base, event.num("now")) // the kernel's clock never goes back

	// The conversation: answered prompts since the last notes.
	prompts, err := items(v, at+".prompts", 0)
	if err != nil {
		return err
	}
	replies, err := items(v, at+".replies", 0)
	if err != nil {
		return err
	}
	answered := -1
	for _, r := range replies {
		n, text := r.num("prompt"), r.values["text"]
		s.tokens = r.num("tokens")
		switch r.values["use"] {
		case "run", "not_run":
			s.history = append(s.history, message{"user", prompts[n].values["text"]}, message{"assistant", text})
			answered, s.asked = n, ""
		case "notes":
			answered, s.asked = n, opening(text, prompts[n].values["text"])
			s.history, s.tokens = nil, 0
		}
	}
	s.prompts = len(prompts)
	var sent uint64 // what came later is not in any prompt
	if s.prompts > 0 {
		p := prompts[s.prompts-1]
		sent = p.version
		if answered < s.prompts-1 {
			s.asked = p.values["text"]
			s.waiting = p.values["messages"] == "yes"
		}
		for i, name := range kindNames {
			if p.values["kind"] == name {
				s.kind = i
			}
		}
	}
	err = s.h.file.Changes(sent, v.Version(), at+".events", func(a trak.Append) error {
		kind, err := v.Text(a.Path + ".kind")
		if kind == "ABORT" {
			s.waiting = false
		}
		return err
	})
	if err != nil {
		return err
	}
	messages, err := items(v, at+".inbox", 0)
	if err != nil {
		return err
	}
	for _, m := range messages {
		if m.version > sent {
			s.inbox = append(s.inbox, m.values["source"]+": "+strings.TrimLeft(indent(m.values["text"]), " "))
		}
	}

	// Results and notes no prompt has told yet, in their order; and the
	// programs that were running.
	untold, err := items(v, at+".notes", 0)
	if err != nil {
		return err
	}
	programs, err := items(v, at+".programs", 0)
	if err != nil {
		return err
	}
	s.programs = len(programs)
	for i, p := range programs {
		end, err := last(v, fmt.Sprintf("%s.programs.%d.end", at, i))
		if err != nil {
			return err
		}
		kind, output := p.values["kind"], p.values["output"]
		if end.values == nil {
			r := &run{n: i + 1, kind: kind, output: output, began: s.kernel.operational_start_time}
			if kind == "job" {
				s.job = r
			} else {
				s.dog, r.began = r, s.h.base
			}
			end_leftover(p.num("group"), strings.TrimSuffix(output, ".out")+".sh")
		} else if end.version > sent {
			text, size := tail(output, s.h.tail)
			end.values = map[string]string{"": result(kind, i+1, end.values["how"], end.num("seconds"), output, text, size)}
			untold = append(untold, end)
		}
	}
	sort.Slice(untold, func(i, j int) bool { return untold[i].version < untold[j].version })
	for _, u := range untold {
		if u.version > sent {
			s.fresh = append(s.fresh, u.values[""])
		}
	}
	return nil
}

// end_leftover kills a program that outlived its harness: its output can't be
// followed any more, and the model may start it again. The process must still
// be that program, since numbers are used again. Without /proc it is left.
func end_leftover(group int, script string) {
	line, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", group))
	if err == nil && group > 1 && strings.Contains(string(line), script) {
		syscall.Kill(-group, syscall.SIGKILL)
	}
}

// recover tells the kernel that what was in flight is over. The job comes
// first: with it gone the kernel wants no more watchdog turns.
func (s *session) recover() {
	const how = "lost: the harness stopped while it ran"
	k := &s.kernel
	if !k.operational_running && !k.watchdog_running && k.inference == NONE {
		s.job, s.dog = nil, nil
		return
	}
	s.tell("The harness was stopped and has started again. Programs that ran were ended.")
	inferring := k.inference != NONE && !k.retry_pending
	job, dog := k.operational_running, k.watchdog_running
	if !job {
		s.job = nil
	}
	if !dog {
		s.dog = nil
	}
	if job {
		if s.job == nil {
			s.deliver(Event{kind: OPERATIONAL_DONE}) // its end was recorded, the event was not
		} else {
			s.ended(s.job, how)
		}
	}
	if dog {
		if s.dog == nil {
			s.deliver(Event{kind: WATCHDOG_DONE})
		} else {
			s.ended(s.dog, how)
		}
	}
	if inferring {
		s.reply = reply{err: fmt.Errorf("the harness was stopped")}
		s.deliver(Event{kind: INFERENCE_DONE, failed: true})
	}
}
