package backend

// The old engine's kind; see engine.go.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// FakeHelp describes what the fake backend understands.
const FakeHelp = `The fake backend answers without a model. In a message:
  <bash> ... </bash>      this script is the reply; the start call is added if it is missing
  @repeat N               N turns that run the scripts in the message, in rotation when there are
                          several, then done. $TURN (1 to N) and $TURNS are set in each script.
                          Without a script: built-in ones that make folders and files in fake-work
  @sleep SECONDS          a script that sleeps, to trip the watchdog
  @output BYTES           a script that prints that much
  @level 1-4              the watchdog level of the replies to this message
  @delay DURATION         wait before each reply (such as 500ms; stays set)
  @rate N                 characters per second (stays set; 0: as the setting pace.reply says)
  @tokens N               tokens each turn adds (stays set)
  @check look|kill|hang|done   what the check script does when the watchdog asks (stays set)
  @fail syntax|nostart [N]     the next N replies are broken that way (default 1)
  @fail nomarker [N]      the next N compactions lack the marker line
  @fail nodone [N]        the next N turns don't call done
  @fail quota [SECONDS]   the quota is used up for that long (default 60)
  @fail login             the login has expired until somebody logs in
Anything else is echoed in the chat and the run ends.`

// engineFake is the kind that answers from directives in the message: no login, no
// network, no model. It is what a first run uses.
func engineFake() Kind {
	return Kind{
		Name:  "fake",
		Label: "Fake backend, for testing",
		Options: []Field{
			{Name: "tokens", Label: "Tokens each turn adds", Default: "1000", Optional: true},
			{Name: "limit", Label: "Context size in tokens", Default: "200000", Optional: true},
			{Name: "delay", Label: "Delay before a reply", Desc: "Such as 500ms", Default: "0s", Optional: true},
		},
		Methods: []Method{{
			Name: "any", Label: "Pretend login",
			Fields: []Field{
				{Name: "user", Label: "User", Optional: true},
				{Name: "password", Label: "Password", Desc: "Anything but the word wrong", Secret: true},
				{Name: "minutes", Label: "Expires after (minutes)", Desc: "Empty: never", Optional: true},
			},
			Do: func(_ context.Context, c Conn, v map[string]string) (Credential, error) {
				if v["password"] == "wrong" {
					return Credential{}, errors.New("wrong password")
				}
				cr := Credential{Note: "pretend login"}
				if m, err := strconv.ParseFloat(v["minutes"], 64); err == nil && m > 0 {
					cr.Expires = c.Clock.Wall().Add(time.Duration(m / c.Clock.Scale() * float64(time.Minute)))
				}
				return cr, nil
			},
		}},
		New: func(c Conn) (Backend, error) {
			f := &fake{conn: c, sessions: map[string]*fakeSession{}, loggedIn: true}
			return f, nil
		},
	}
}

type fakeSession struct {
	loop                              []string // the scripts of @repeat, taken in rotation
	at, of                            int      // turns done and wanted
	level                             string
	check                             string
	delay                             time.Duration
	rate                              float64
	tokens                            int64
	syntax, nostart, nomarker, nodone int

	turn int    // the turn last answered, and the answer: a retry gets it again
	text string // without its directives applied twice
}

type fake struct {
	conn Conn

	mu       sync.Mutex
	sessions map[string]*fakeSession
	loggedIn bool
	expires  time.Time
	quota    time.Time // blocked until then, in the clock's time
}

func (f *fake) SetCredential(c *Credential) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loggedIn, f.expires = c != nil, time.Time{}
	if c != nil {
		f.expires = c.Expires
	}
}

func (f *fake) NeedsLogin() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.loggedIn
}

func (f *fake) option(name string, def int64) int64 {
	if n, err := strconv.ParseInt(f.conn.Options[name], 10, 64); err == nil {
		return n
	}
	return def
}

func (f *fake) session(id string) *fakeSession {
	s := f.sessions[id]
	if s == nil {
		s = &fakeSession{check: "look", tokens: f.option("tokens", 1000)}
		if d, err := time.ParseDuration(f.conn.Options["delay"]); err == nil {
			s.delay = d
		}
		f.sessions[id] = s
	}
	return s
}

func (f *fake) Chat(ctx context.Context, r Request, onText func(string)) (Reply, error) {
	f.mu.Lock()
	s := f.session(r.Meta.Session)
	if s.text == "" || s.turn != r.Meta.Turn {
		s.turn, s.text = r.Meta.Turn, f.reply(s, r.Meta)
	}
	text := s.text
	var fail error
	if now := f.conn.Clock.Now(); now.Before(f.quota) {
		// The quota runs on the clock's time; the error carries real time.
		left := time.Duration(float64(f.quota.Sub(now)) / f.conn.Clock.Scale())
		fail = &QuotaError{Until: f.conn.Clock.Wall().Add(left), Msg: "the fake quota is used up"}
	} else if !f.loggedIn || !f.expires.IsZero() && f.conn.Clock.Wall().After(f.expires) {
		f.loggedIn = false
		fail = &LoginError{Msg: "the fake login has expired"}
	}
	delay, rate := s.delay, s.rate
	used := int64(len(r.Messages)+1) / 2 * s.tokens
	f.mu.Unlock()

	if err := f.conn.Clock.Sleep(ctx, delay); err != nil {
		return Reply{}, err
	}
	if fail != nil {
		return Reply{}, fail
	}
	pace := func() float64 {
		if rate > 0 || r.Pace == nil {
			return rate
		}
		return r.Pace()
	}
	if err := stream(ctx, f.conn.Clock, text, pace, onText); err != nil {
		return Reply{}, err
	}
	return Reply{Text: text, Used: used, Limit: f.option("limit", 200000)}, nil
}

var (
	fakeBash      = regexp.MustCompile(`(?s)<bash>\r?\n?(.*?)</bash>`)
	fakeDirective = regexp.MustCompile(`(?m)^[ \t]*@(\w+)[ \t]*(.*?)[ \t]*\r?$`)
)

// directives applies the message's directives and returns the script lines
// they ask for.
func (f *fake) directives(s *fakeSession, text string) (lines []string, any bool) {
	for _, m := range fakeDirective.FindAllStringSubmatch(text, -1) {
		args := strings.Fields(m[2])
		arg := func(i int, def string) string {
			if i < len(args) {
				return args[i]
			}
			return def
		}
		num := func(i int, def int64) int64 {
			if n, err := strconv.ParseInt(arg(i, ""), 10, 64); err == nil && n >= 0 {
				return n
			}
			return def
		}
		any = true
		switch m[1] {
		case "repeat":
			s.at, s.of = 0, int(num(0, 1))
		case "sleep":
			if _, err := strconv.ParseFloat(arg(0, ""), 64); err == nil {
				lines = append(lines, "sleep "+arg(0, ""))
			}
		case "output":
			lines = append(lines, fmt.Sprintf("head -c %d /dev/zero | tr '\\0' x | fold -w 99", num(0, 1000)))
		case "level":
			if n := num(0, 1); n >= 1 && n <= 4 {
				s.level = strconv.FormatInt(n, 10)
			}
		case "delay":
			if d, err := time.ParseDuration(arg(0, "")); err == nil {
				s.delay = d
			}
		case "rate":
			s.rate = float64(num(0, 0))
		case "tokens":
			s.tokens = num(0, 1000)
		case "check":
			s.check = arg(0, "look")
		case "fail":
			switch arg(0, "") {
			case "syntax":
				s.syntax = int(num(1, 1))
			case "nostart":
				s.nostart = int(num(1, 1))
			case "nomarker":
				s.nomarker = int(num(1, 1))
			case "nodone":
				s.nodone = int(num(1, 1))
			case "quota":
				f.quota = f.conn.Clock.Now().Add(time.Duration(num(1, 60)) * time.Second)
			case "login":
				f.loggedIn = false
			}
		default:
			lines = append(lines, "# unknown directive @"+m[1])
		}
	}
	return lines, any
}

// reply writes the script that the model would have written.
func (f *fake) reply(s *fakeSession, m Meta) string {
	cmd := m.Prefix
	script := func(summary string, lines ...string) string {
		level := s.level
		if level == "" {
			level = "1"
		}
		return fmt.Sprintf("%s start %s %s\n%s\n", cmd, level, quote(summary), strings.Join(lines, "\n"))
	}
	if m.Kind == "compact" {
		marker := m.Marker
		if s.nomarker > 0 {
			s.nomarker--
			marker = "(this document was cut short)"
		}
		return script("Rewrite the session document",
			"cat > "+quote(m.Document)+" <<'END_OF_DOCUMENT'",
			"# Session document",
			"",
			fmt.Sprintf("Written by the fake backend at turn %d. %d turns of the loop are left.", m.Turn, s.of-s.at),
			marker,
			"END_OF_DOCUMENT")
	}
	var own []string // the scripts in the message
	for _, b := range fakeBash.FindAllStringSubmatch(m.Message, -1) {
		own = append(own, b[1])
	}
	var lines []string
	var directed bool
	if m.Message != "" {
		s.level, s.at, s.of = "", 0, 0 // a message replaces what was under way
		lines, directed = f.directives(s, fakeBash.ReplaceAllString(m.Message, ""))
		if s.of > 0 {
			s.loop = own
			if len(own) == 0 {
				s.loop = fakeWork
			}
			if len(lines) > 0 { // @sleep and @output run in every turn
				s.loop = append([]string{}, s.loop...)
				for i := range s.loop {
					s.loop[i] += "\n" + strings.Join(lines, "\n")
				}
			}
		}
	}
	// A broken reply comes before whatever else was asked for.
	switch {
	case s.syntax > 0:
		s.syntax--
		return script("A reply with a syntax error", "if then ((")
	case s.nostart > 0:
		s.nostart--
		return "echo 'this reply has no start call'\n"
	}
	if m.Kind == "watchdog" || m.Kind == "timeout" {
		if own != nil {
			return f.own(cmd, s, strings.Join(own, "\n"), "A script from the message")
		}
		if m.Message != "" {
			return script("Answer while the script runs", cmd+" chat "+quote("While the script runs: "+first(m.Message)))
		}
		check := s.check
		if m.Kind == "timeout" {
			check = "look" // a check that hangs is asked for a shorter one
		}
		switch check {
		case "kill":
			return script("Kill the running script", cmd+" kill")
		case "hang":
			return script("A check that takes too long", "echo 'checking'", "sleep 3600")
		case "done":
			return script("Kill the script and stop", cmd+" kill", cmd+" done 'Killed by the check.'")
		}
		return script("Look at the running script", "echo 'still running'", "date")
	}
	if s.at < s.of {
		body := s.loop[s.at%len(s.loop)]
		s.at++
		reply := f.own(cmd, s, body, fmt.Sprintf("Turn %d of %d", s.at, s.of))
		// The counter goes right after the start call, which must come first.
		head, rest := cutStart(reply, cmd)
		reply = fmt.Sprintf("%sTURN=%d TURNS=%d\n%s", head, s.at, s.of, rest)
		if s.at == s.of {
			reply = strings.TrimRight(reply, "\n") + fmt.Sprintf("\n%s done 'Ran %d turns.'\n", cmd, s.of)
		}
		return reply
	}
	if own != nil {
		return f.own(cmd, s, strings.Join(own, "\n"), "A script from the message")
	}
	if len(lines) > 0 {
		return script("As directed", lines...)
	}
	if s.nodone > 0 {
		s.nodone--
		return script("A turn that does not call done", "echo 'not done yet'")
	}
	if m.Message != "" && !directed {
		return script("Echo the message", cmd+" chat "+quote("You said: "+first(m.Message)), cmd+" done 'Answered.'")
	}
	return script("Finish", cmd+" done 'All the fake work is done.'")
}

// own returns the user's script, with the start call if it is missing.
func (f *fake) own(cmd string, s *fakeSession, script, summary string) string {
	if _, rest := cutStart(script, cmd); rest != script {
		return script
	}
	level := s.level
	if level == "" {
		level = "1"
	}
	return cmd + " start " + level + " " + quote(summary) + "\n" + script
}

// cutStart splits a script after the line of its start call. Without one, the
// whole script is the rest.
func cutStart(script, cmd string) (head, rest string) {
	end := 0
	for _, line := range strings.SplitAfter(script, "\n") {
		end += len(line)
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, cmd+" start ") {
			break
		}
		head = script[:end]
		if !strings.HasSuffix(head, "\n") {
			head += "\n"
		}
		return head, script[end:]
	}
	return "", script
}

// fakeWork is what @repeat runs when the message has no script: small changes
// to real files, different every turn.
var fakeWork = []string{
	"mkdir -p \"fake-work/dir-$((TURN % 20))\"\necho \"made the folder of turn $TURN\"\n",
	"mkdir -p fake-work/notes\nprintf 'turn %s of %s\\n' \"$TURN\" \"$TURNS\" > \"fake-work/notes/$TURN.txt\"\necho \"wrote fake-work/notes/$TURN.txt\"\n",
	"mkdir -p fake-work\nfor ((i = 1; i <= TURN % 7 + 1; i++)); do echo \"turn $TURN line $i\"; done | tee -a fake-work/log.txt\n",
	"mkdir -p fake-work\nset -- fake-work/*\necho \"turn $TURN sees $# entries in fake-work\"\n",
}

// first shortens a message to one line for an echo.
func first(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = strings.ToValidUTF8(s[:300], "") + "…"
	}
	return s
}

// quote makes one shell word.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
