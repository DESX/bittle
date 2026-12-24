package bittle

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	trak "github.com/desx/trak/go"

	"github.com/desx/bittle/backend"
	"github.com/desx/bittle/internal/shell"
	"github.com/desx/bittle/internal/store"
)

// session is the live side of one session. The trak file is the truth; this
// holds what is under way. One goroutine runs the loop while there is work,
// and alone touches the fields marked (loop).
type session struct {
	e    *Engine
	n    int
	id   string // s12
	path string // sessions.12

	parent string // path, or ""
	audits string // the task an audit session looks at
	depth  int
	folder string
	mark   string

	conv     []backend.Message // the model session so far (loop)
	loaded   bool              // conv and held were read back (loop)
	document string            // the session document conv starts from (loop)
	held     []string          // what the next prompt must tell first (loop)
	compact  bool              // the context is over its limit (loop)

	mu       sync.Mutex
	running  bool
	cancel   context.CancelFunc
	stopped  bool          // the person pressed stop
	stopAt   uint64        // messages sent before that
	wake     chan struct{} // a message came
	consumed uint64        // messages delivered
	used     int64         // tokens in the context
	cached   values        // settings, until they change
	conn     *shell.Conn
	connKey  string
	approval *approval
	drive    *drive // the run under way, if one is
	verdict  bool   // an audit session has given it

	state     string
	detail    string
	since     time.Time
	turn      int // the turn the state is about
	received  int64
	bash      int64
	liveTurns map[int]*liveTurn
	liveTimer *time.Timer
	before    string // the state to go back to after a question
	asked     int    // questions open

	runMu sync.Mutex // held from starting a script to having it in runs
	runs  map[int]*run
	main  *run

	dialMu sync.Mutex
}

// liveTurn is what a turn has produced before it is written to the file.
type liveTurn struct {
	reply []byte
	out   *output
}

// message is one entry of the inbox.
type message struct {
	from, source, text string
	quiet              bool
}

func loadSession(e *Engine, n int) (*session, error) {
	path := fmt.Sprintf("sessions.%d", n)
	view := e.w.Latest()
	o := store.Obj(view, path)
	if o == nil {
		return nil, fmt.Errorf("there is no session s%d", n)
	}
	v := store.Values(o)
	s := &session{
		e: e, n: n, id: fmt.Sprintf("s%d", n), path: path,
		parent: v["parent"], audits: v["audits"], depth: int(store.ParseNum(v["depth"])), folder: v["folder"], mark: v["mark"],
		wake: make(chan struct{}, 1), liveTurns: map[int]*liveTurn{}, runs: map[int]*run{},
	}
	st := store.Last(o, "state")
	sv := store.Values(st)
	s.state, s.detail, s.since = sv["state"], sv["detail"], store.Created(st)
	if s.state == "" {
		s.state = "idle"
	}
	if last := store.Last(o, "turns"); last != nil {
		s.turn = store.Index(last.Path())
		s.consumed = uint64(store.Num(last, "inbox"))
		s.used = usedOf(o)
	}
	return s, nil
}

func (s *session) settings() values {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached == nil {
		s.cached = readSettings(s.e.w.Latest(), s.path+".settings", sessionSettings)
	}
	return s.cached // never changed once made
}

func (s *session) dropSettings() {
	s.mu.Lock()
	s.cached = nil
	s.mu.Unlock()
}

func (s *session) global(key string) string {
	return store.Text(s.e.w.Latest(), "global."+key)
}

func (s *session) append(list string, v any) (string, error) {
	a, err := s.e.w.Append(s.path+"."+list, v)
	return a.Path, err
}

// setState records what the session is doing. The strip and the status bar
// are drawn from it.
func (s *session) setState(state, detail string, turn int) {
	detail = oneLine(detail, 500)
	s.mu.Lock()
	same := s.state == state && s.detail == detail && s.turn == turn
	s.state, s.detail, s.turn = state, detail, turn
	if !same {
		s.since = s.e.clock.Wall()
	}
	s.mu.Unlock()
	if same {
		return
	}
	v := map[string]any{"state": state, "turn": turn}
	if detail != "" {
		v["detail"] = detail
	}
	if _, err := s.append("state", v); err != nil {
		s.e.logf("%s: state: %v", s.id, err)
	}
	s.tick()
}

// tick tells the page that live numbers changed, at most ten times a second
// and always once after the last change.
func (s *session) tick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.liveTimer == nil {
		s.liveTimer = time.AfterFunc(100*time.Millisecond, func() {
			s.mu.Lock()
			s.liveTimer = nil
			received, bash := s.counts()
			ev := Event{"type": "live", "session": s.id, "turn": s.turn, "state": s.state, "detail": s.detail, "since": s.since.UnixMilli(), "received": received, "bash": bash, "used": s.used, "text": s.liveTail()}
			s.mu.Unlock()
			s.e.publish(ev)
		})
	}
}

// counts returns the bytes received and printed in the turn the state is
// about: while a check runs beside a script, two turns are live. The caller
// holds s.mu.
func (s *session) counts() (received, bash int64) {
	if l := s.liveTurns[s.turn]; l != nil {
		s.received, s.bash = int64(len(l.reply)), 0
		if l.out != nil {
			s.bash = l.out.delivered()
		}
	}
	return s.received, s.bash
}

// liveTail is the end of what the current turn produces: the reply while it
// comes, then the script's output. The caller holds s.mu.
func (s *session) liveTail() string {
	l := s.liveTurns[s.turn]
	if l == nil {
		return ""
	}
	b := l.reply
	if l.out != nil {
		b = l.out.visible()
	}
	if len(b) > 400 {
		b = b[len(b)-400:]
	}
	return strings.ToValidUTF8(string(b), "")
}

const askingDetail = "the run context asks for a login"

// asking shows that the run context waits for a person.
func (s *session) asking(on bool) {
	s.mu.Lock()
	if on {
		s.asked++
	} else {
		s.asked--
	}
	n, before, turn := s.asked, s.before, s.turn
	// The session can have been stopped in the meantime.
	still := s.state == "trouble" && s.detail == askingDetail
	if on && n == 1 {
		s.before = s.state
	}
	s.mu.Unlock()
	if on {
		s.setState("trouble", askingDetail, turn)
	} else if n == 0 && still {
		s.setState(before, "", turn)
	}
}

// connect returns the connection to the run context, opening it if needed.
func (s *session) connect(ctx context.Context) (*shell.Conn, error) {
	s.dialMu.Lock()
	defer s.dialMu.Unlock()
	set := s.settings()
	key := set["context"] + "\n" + set["workdir"]
	s.mu.Lock()
	c, same := s.conn, s.connKey == key
	busy := len(s.runs) > 0
	s.mu.Unlock()
	if c != nil && c.Alive() && (same || busy) {
		return c, nil
	}
	if c != nil {
		c.Close()
	}
	hops, err := shell.ParseContext(set["context"])
	if err != nil {
		return nil, err
	}
	o := shell.Options{
		Hops: hops, Workdir: set["workdir"], Folder: s.folder, Prefix: s.e.cfg.Prefix,
		Programs: shell.Programs{Bash: s.global("bash"), SSH: s.global("ssh"), Docker: s.global("docker"), WSL: s.global("wsl")},
		Request:  s.request,
	}
	if len(hops) > 0 && hops[0].Kind == "ssh" {
		o.Env = s.e.asks.env(s.id)
	}
	c, err = shell.Dial(ctx, o)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.conn, s.connKey = c, key
	s.mu.Unlock()
	return c, nil
}

func (s *session) disconnect() {
	s.mu.Lock()
	c := s.conn
	s.conn = nil
	s.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// withConn runs fn with a connection, and once more on a new one if the old
// one turns out to be gone.
func (s *session) withConn(ctx context.Context, fn func(*shell.Conn) error) error {
	for try := 0; ; try++ {
		c, err := s.connect(ctx)
		if err != nil {
			return err
		}
		if err = fn(c); err == nil || try > 0 || !errors.Is(err, shell.ErrLost) {
			return err
		}
	}
}

// send puts a message in the inbox. It wakes an idle session, and reaches a
// busy one as an early watchdog turn.
func (s *session) send(m message) error {
	v := map[string]any{"from": m.from, "text": m.text}
	if m.source != "" {
		v["source"] = m.source
	}
	if m.quiet {
		v["quiet"] = "on"
	}
	if _, err := s.append("inbox", v); err != nil {
		return err
	}
	if m.quiet {
		return nil
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return nil
	}
	s.e.mu.Lock()
	defer s.e.mu.Unlock()
	if s.e.closed {
		return trak.ErrClosed
	}
	s.running = true
	s.e.wg.Add(1)
	go s.work()
	return nil
}

// inbox reads the messages that were not delivered yet. upTo is what consumed
// becomes when they are.
func (s *session) inbox() (msgs []message, loud bool, upTo uint64) {
	s.mu.Lock()
	from := s.consumed
	s.mu.Unlock()
	l := store.List(s.e.w.Latest(), s.path+".inbox")
	if l == nil || l.Count() <= from {
		return nil, false, from
	}
	l.RangeAll(from, l.Count(), func(_ uint64, item any) error {
		o, _ := item.(*trak.Object)
		v := store.Values(o)
		m := message{from: v["from"], source: v["source"], text: v["text"], quiet: v["quiet"] == "on"}
		msgs = append(msgs, m)
		loud = loud || !m.quiet
		return nil
	})
	return msgs, loud, l.Count()
}

// stop ends whatever the session is doing.
func (s *session) stop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running || s.cancel == nil {
		return false
	}
	if l := store.List(s.e.w.Latest(), s.path+".inbox"); l != nil {
		s.stopAt = l.Count()
	}
	s.stopped = true
	s.cancel()
	return true
}

// outcome is how a run of turns ended.
type outcome struct {
	state  string // idle or trouble
	detail string // for the status bar
	text   string // for whoever is notified
}

// work runs the loop until there is nothing left to do.
func (s *session) work() {
	defer s.e.wg.Done()
	for {
		ctx, cancel := context.WithCancel(s.e.ctx)
		s.mu.Lock()
		s.cancel, s.stopped = cancel, false
		s.mu.Unlock()
		began := uint64(0)
		if l := store.List(s.e.w.Latest(), s.path+".inbox"); l != nil {
			began = l.Count()
		}
		out := s.loop(ctx)
		s.mu.Lock()
		stopped := s.stopped
		s.approval = nil
		s.mu.Unlock()
		cancel()
		switch {
		case s.e.ctx.Err() != nil:
			out = outcome{state: "idle", detail: "the engine was closed"}
		case stopped:
			out = outcome{state: "idle", detail: "stopped by you", text: "stopped by the user"}
		}
		if out.state == "idle" && s.auditing() {
			out.state = "auditing"
		}
		if s.local() {
			s.disconnect() // cheap to open again
		}
		s.setState(out.state, out.detail, s.lastTurn())
		// A message may have come since the loop last looked. From here on,
		// send starts a new goroutine.
		s.mu.Lock()
		again := false
		if s.e.ctx.Err() == nil {
			at := s.consumed
			if stopped {
				at = max(at, s.stopAt) // what came before the stop waits for the next message
			}
			if out.state == "trouble" {
				at = max(at, began) // not delivered, but trying again at once would never end
			}
			again = s.loudAfter(at)
		}
		if !again {
			s.running, s.cancel = false, nil
		}
		s.mu.Unlock()
		if again {
			continue
		}
		switch {
		case s.e.ctx.Err() != nil:
		case out.state == "auditing":
			s.settle("the audit has ended") // it may have while this run was ending
		default:
			s.notify(out.text)
		}
		if s.audits != "" {
			s.e.auditEnded(s)
		}
		return
	}
}

// loudAfter reports whether a message that wakes came after the first n.
func (s *session) loudAfter(n uint64) bool {
	l := store.List(s.e.w.Latest(), s.path+".inbox")
	if l == nil {
		return false
	}
	for i := n; i < l.Count(); i++ {
		x, err := l.Item(int64(i))
		if o, ok := x.(*trak.Object); err == nil && ok && store.Values(o)["quiet"] != "on" {
			return true
		}
	}
	return false
}

func (s *session) local() bool {
	hops, err := shell.ParseContext(s.settings()["context"])
	return err == nil && len(hops) == 0
}

func (s *session) lastTurn() int { return max(0, store.Len(s.e.w.Latest(), s.path+".turns")-1) }

func (s *session) name() string { return store.Text(s.e.w.Latest(), s.path+".name") }

// notify tells whoever asked that the session has stopped.
func (s *session) notify(text string) {
	v := store.LastValues(s.e.w.Latest(), s.path+".notify")
	if text == "" {
		text = "stopped"
	}
	if v["person"] == "on" {
		s.e.publish(Event{"type": "notify", "session": s.id, "name": s.name(), "text": text})
	}
	if id := pathID(v["session"]); id != "" && id != s.id {
		t, err := s.e.session(id)
		if err == nil {
			err = t.send(message{from: "session", source: s.path, text: fmt.Sprintf("Session %s (%s) has stopped: %s", s.id, s.name(), text)})
		}
		if err != nil {
			s.e.logf("%s: notify %s: %v", s.id, id, err)
		}
	}
}

// loadConversation reads the current model session back from the file.
func (s *session) loadConversation() error {
	if s.loaded {
		return nil
	}
	view := s.e.w.Latest()
	first := uint64(0)
	if c := store.Last(view, s.path+".contexts"); c != nil {
		v := store.Values(c)
		first, s.document = uint64(store.ParseNum(v["first"])), v["document"]
	}
	s.conv, s.held = nil, nil
	l := store.List(view, s.path+".turns")
	if l != nil {
		var last *trak.Object
		err := l.RangeAll(first, l.Count(), func(_ uint64, item any) error {
			o, _ := item.(*trak.Object)
			s.addPrompt(store.Text(o, "prompt"))
			if r := store.Last(o, "reply"); r != nil {
				s.conv = append(s.conv, backend.Message{Role: "assistant", Text: store.Text(r, "text")})
			}
			if k := store.Text(o, "kind"); k != "watchdog" && k != "timeout" {
				last = o
			}
			return nil
		})
		if err != nil {
			return err
		}
		// What came of the last script was never told: the next prompt would
		// have been a later turn.
		if last != nil {
			reply := store.LastValues(last, "reply")
			exit := store.LastValues(last, "exit")
			launch := store.LastValues(last, "launch")
			switch {
			case len(reply) == 0:
			case reply["check"] != "ok":
				s.hold(refusal(reply["check"], reply["error"], s.e.cfg.Prefix))
			case len(exit) > 0:
				o := newOutput(1<<62, 0)
				o.add([]byte(exit["output"]), false)
				o.setSize(store.ParseNum(exit["bytes"]))
				s.hold(s.ended(o, exit["reason"], int(store.ParseNum(exit["code"])), time.Duration(store.ParseNum(exit["duration"]))*time.Millisecond, launch["file"], s.settings().num("output.max")))
			case launch["approval"] == "rejected":
				s.hold(rejection(launch["reason"]))
			default:
				s.hold("[automated] Your last script was interrupted: the harness was restarted. Its output until then is in " + s.folder + "/out.")
			}
		}
	}
	s.loaded = true
	return nil
}

// addPrompt adds what is sent to the model. A prompt that never got a reply is
// sent again together with the next one, since the sides must take turns.
func (s *session) addPrompt(text string) {
	if n := len(s.conv); n > 0 && s.conv[n-1].Role == "user" {
		s.conv[n-1].Text += "\n\n" + text
		return
	}
	s.conv = append(s.conv, backend.Message{Role: "user", Text: text})
}

func (s *session) hold(text string) { s.held = append(s.held, text) }

// promptText puts a prompt together: what is held, the messages, a last word.
func (s *session) promptText(msgs []message, last string) string {
	var parts []string
	if len(s.conv) == 0 {
		parts = append(parts, s.basePrompt())
		if s.document != "" {
			parts = append(parts, "[automated] This is the session document. You wrote it yourself; the conversation before it is gone.\n\n"+s.document)
		}
	}
	parts = append(parts, s.held...)
	s.held = nil
	for _, m := range msgs {
		head := "[automated]"
		switch m.from {
		case "user":
			head = "[user " + s.mark + "]"
		case "session":
			head = "[session " + pathID(m.source) + "]"
		}
		// Nobody but the user may look like the user.
		text := m.text
		if m.from != "user" {
			text = strings.ReplaceAll(text, s.mark, "…")
		}
		parts = append(parts, head+"\n"+text)
	}
	if last != "" {
		parts = append(parts, last)
	}
	return strings.Join(parts, "\n\n")
}

func (s *session) basePrompt() string {
	set := s.settings()
	more := ""
	if set.on("allow.start") || set.on("allow.search") {
		more = section(section(promptSessions, "start", set.on("allow.start")), "search", set.on("allow.search"))
	}
	return fill(strings.ReplaceAll(set["prompts.base"], "{{more}}", more),
		"cmd", s.e.cfg.Prefix, "mark", s.mark, "dir", s.folder,
		"w1", set.limit("w1"), "w2", set.limit("w2"), "w3", set.limit("w3"), "w4", set.limit("w4"))
}

func (v values) limit(level string) string { return human(v.duration("watchdog." + level)) }

func (v values) duration(key string) time.Duration {
	return time.Duration(v.seconds(key) * float64(time.Second))
}

// human writes a duration for a prompt.
func human(d time.Duration) string {
	switch {
	case d < 10*time.Second:
		return fmt.Sprintf("%.1f s", d.Seconds())
	case d < 2*time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()+0.5))
	case d < 2*time.Hour:
		d = d.Round(time.Second)
		if d%time.Minute == 0 {
			return fmt.Sprintf("%d min", int(d.Minutes()))
		}
		return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%.1f h", d.Hours())
}
