// Package secret lets a person type a password, a passphrase or a one-time
// code for ssh, and decide on host keys, without the value passing through
// anything but this process's memory and the waiting ssh.
//
// ssh runs the application's own binary as SSH_ASKPASS. Main, called first in
// main, sees that, asks the Server over a private unix socket with a one-time
// token, and prints the answer for ssh. The Server shows the question to the
// person through its Handler and widget. The application gets a token's
// variables from Env, starts ssh with them, and ties them to that ssh
// process with Bind.
package secret

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	socketEnv = "BITTLE_ASKPASS_SOCKET"
	tokenEnv  = "BITTLE_ASKPASS_TOKEN" // hop 1's; hop n's is BITTLE_ASKPASS_TOKEN_n
	// HopEnv tells an ssh of a chain which hop it is, so its askpass picks
	// that hop's token. The application sets it, as shell does, for every
	// ssh past the first; without it the askpass takes hop 1's.
	HopEnv   = "BITTLE_SSH_HOP"
	maxValue = 4096
)

// tokenName is the variable that holds hop n's token.
func tokenName(hop string) string {
	if hop == "" || hop == "0" || hop == "1" {
		return tokenEnv
	}
	return tokenEnv + "_" + hop
}

// Main must be the first thing an application's main does. If ssh started
// this process as its askpass program, Main asks the Server, prints the
// answer and exits: 0 with an answer, 1 on a refusal. Otherwise it returns.
// On Linux it makes itself non-dumpable once the Server has looked at it,
// before it sends the token.
func Main() {
	path := os.Getenv(socketEnv)
	if path == "" {
		return
	}
	prompt := ""
	if len(os.Args) > 1 {
		prompt = os.Args[1]
	}
	if !askpass(path, os.Getenv(tokenName(os.Getenv(HopEnv))), prompt, os.Stdout, noDump) {
		os.Exit(1)
	}
	os.Exit(0)
}

// askpass asks the Server: it connects, waits for the Server's "+", which
// says the peer check passed, calls checked, then sends its call.
func askpass(path, token, prompt string, out io.Writer, checked func()) bool {
	c, err := net.Dial("unix", path)
	if err != nil {
		return false
	}
	defer c.Close()
	var go1 [1]byte
	if _, err := io.ReadFull(c, go1[:]); err != nil || go1[0] != '+' {
		return false
	}
	if checked != nil {
		checked()
	}
	if json.NewEncoder(c).Encode(call{Token: token, Prompt: prompt}) != nil {
		return false
	}
	var buf [3 + maxValue + 1]byte
	n, _ := io.ReadFull(c, buf[:])
	defer clear(buf[:])
	if n < 3 || string(buf[:3]) != "ok\n" || n > 3+maxValue {
		return false
	}
	buf[n] = '\n'
	_, err = out.Write(buf[3 : n+1])
	return err == nil
}

type call struct {
	Token  string `json:"token"`
	Prompt string `json:"prompt"`
}

// Target is where the application itself sends ssh. The widget shows it,
// since a prompt's text can claim anything.
type Target struct {
	User    string `json:"user"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	Hop     int    `json:"hop"`            // which hop of a chain; 1 is the first
	Hops    int    `json:"hops,omitempty"` // how many ssh hops of the chain run here, each under the next; 0 is 1
	Purpose string `json:"purpose"`        // such as "run context of session 3"
	// KnownHosts is the known-hosts file this ssh uses (SSHOptions'). With
	// an OpenSSH before 8.4 a host-key question is believed only if this
	// file agrees (see confirmHostKey); without it there, it is refused.
	KnownHosts string `json:"-"`
}

func (t Target) String() string {
	s := t.User + "@" + knownName(t)
	if t.Purpose != "" {
		s += " (" + t.Purpose + ")"
	}
	return s
}

// Kinds of question.
const (
	KindSecret     = "secret"     // a password, passphrase or code
	KindHostKey    = "hostkey"    // ssh asks whether to trust an unknown key
	KindNewKeyType = "newkeytype" // unknown, though keys of other types are known for the host
	KindChangedKey = "changedkey" // the key changed; replace it?
	KindNotice     = "notice"     // something the person should know; only /cancel ends it
)

// Question is what the person sees. Prompt was written by ssh or the remote
// side and is never trusted; Target is the application's own.
type Question struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Target      Target `json:"target"`
	Prompt      string `json:"prompt"`
	Remote      bool   `json:"remote"` // the prompt came from ssh or the remote side
	Fingerprint string `json:"fingerprint,omitempty"`
	Old         string `json:"old,omitempty"`   // a changed key's old fingerprint
	Again       int    `json:"again,omitempty"` // how many questions of this kind for this target came in the last hour before it

	answer chan []byte // nil: refused
}

// Event tells that a question started or stopped waiting. It never holds a
// value.
type Event struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Target  Target `json:"target"`
	Waiting bool   `json:"waiting"`
}

type Options struct {
	Dir     string        // where the socket's folder is made; "" is the temp dir
	Timeout time.Duration // how long a question waits; 0 is 5 minutes
	// TokenLife is how long a token waits for its next question: from Env
	// to Bind, from Bind to the first, and from the end of any question of
	// the tokens bound together to the next; while one of those waits, none
	// expires. 0 is 1 minute. Make it at least ssh's ConnectTimeout.
	TokenLife time.Duration
	Logf      func(format string, args ...any) // never given a value
	Events    func(Event)                      // for web's event stream; the widget polls without it
	SSH       string                           // the ssh program, for its version (see Target.KnownHosts); "" is "ssh"
}

type ticket struct {
	target Target
	depth  int // how many ssh processes its askpass has above it, its own included
	ctx    context.Context
	cancel context.CancelFunc
	until  time.Time     // before Bind: Bind must come before this
	bound  chan struct{} // closed by Bind
	bind   *binding      // set once, by Bind
	asked  int           // questions so far
	busy   bool
}

// binding is the ssh process that Bind tied tokens to, and their shared
// life: a chain's hops ask one after another.
type binding struct {
	pid   int
	start uint64
	exe   fileID
	busy  int       // questions of these tokens that wait
	until time.Time // the next question must come before this, unless one waits
}

func (t *ticket) expired(now time.Time) bool {
	if t.bind != nil {
		return t.bind.busy == 0 && now.After(t.bind.until)
	}
	return now.After(t.until)
}

// Server holds the socket, the tokens and the waiting questions.
type Server struct {
	o    Options
	dir  string
	path string
	ln   net.Listener
	self string // SSH_ASKPASS
	exe  fileID // this program's file
	stop chan struct{}

	mu      sync.Mutex
	next    int
	tickets map[string]*ticket
	pending map[string]*Question
	asked   map[string][]time.Time // when questions came, by kind and target, for Again

	version sync.Once
	old     bool // ssh is OpenSSH before 8.4, or not known to be later
}

// New listens on a unix socket, mode 0600, in a fresh folder of mode 0700.
func New(o Options) (*Server, error) {
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Minute
	}
	if o.TokenLife == 0 {
		o.TokenLife = time.Minute
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.SSH == "" {
		o.SSH = "ssh"
	}
	self, err := askpassPath()
	if err != nil {
		return nil, err
	}
	exe, err := selfExe()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(o.Dir, "bittle-secret-") // 0700
	if err != nil {
		return nil, err
	}
	s := &Server{o: o, dir: dir, path: filepath.Join(dir, "s"), self: self, exe: exe, stop: make(chan struct{}),
		tickets: map[string]*ticket{}, pending: map[string]*Question{}, asked: map[string][]time.Time{}}
	if len(s.path) > 100 {
		err = fmt.Errorf("socket path too long for unix sockets: %s", s.path)
	} else if s.ln, err = net.Listen("unix", s.path); err == nil {
		err = os.Chmod(s.path, 0o600)
	}
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	go func() {
		for {
			c, err := s.ln.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	go s.sweep()
	return s, nil
}

// sweep removes tokens that expired unused, until Close.
func (s *Server) sweep() {
	tick := time.NewTicker(min(max(s.o.TokenLife/2, 50*time.Millisecond), 10*time.Second))
	defer tick.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-tick.C:
		}
		s.mu.Lock()
		now := time.Now()
		for tok, t := range s.tickets {
			if !t.busy && t.expired(now) {
				t.cancel()
				delete(s.tickets, tok)
			}
		}
		s.mu.Unlock()
	}
}

// Close stops listening, ends every question and removes the folder.
func (s *Server) Close() error {
	err := s.ln.Close()
	s.mu.Lock()
	select {
	case <-s.stop:
	default:
		close(s.stop)
	}
	for tok, t := range s.tickets {
		t.cancel()
		delete(s.tickets, tok)
	}
	s.mu.Unlock()
	os.RemoveAll(s.dir)
	return err
}

// Env issues a token for one ssh process and returns what to add to its
// environment. In a chain whose ssh hops each run here, hop n's ssh started
// as the ProxyCommand of hop n+1's (Target.Hop and Hops), the variables of
// every hop go into the outermost ssh's environment: the token's variable is
// the hop's own, and each ssh's askpass picks its hop's by HopEnv. Once
// that ssh has started, Bind must tie the token to it: on Linux an unbound
// token answers nothing. Call done (Env's or Bind's) once the login is
// known to have worked or failed, and at the latest when that ssh has
// ended: it voids the token and ends a question that still waits. A token
// that is not used within Options.TokenLife is void too.
func (s *Server) Env(t Target) (env []string, done func(ok bool)) {
	b := make([]byte, 32)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	hop, hops := max(t.Hop, 1), max(t.Hops, 1)
	depth := hops - hop + 1 // 0, never met, for a hop past the chain's end
	if hop > hops {
		depth = 0
	}
	s.tickets[tok] = &ticket{target: t, depth: depth, ctx: ctx, cancel: cancel, until: time.Now().Add(s.o.TokenLife),
		bound: make(chan struct{})}
	s.mu.Unlock()
	env = []string{"SSH_ASKPASS=" + s.self, "SSH_ASKPASS_REQUIRE=force", socketEnv + "=" + s.path,
		tokenName(fmt.Sprint(hop)) + "=" + tok}
	if os.Getenv("DISPLAY") == "" {
		env = append(env, "DISPLAY=:0") // older ssh asks only with one
	}
	var once sync.Once
	return env, func(ok bool) {
		once.Do(func() {
			s.void(tok)
			cancel()
			s.o.Logf("secret: login to %s %s", t, map[bool]string{true: "worked", false: "failed"}[ok])
		})
	}
}

func (s *Server) void(tok string) {
	s.mu.Lock()
	delete(s.tickets, tok)
	s.mu.Unlock()
}

// Bind ties the tokens in env, which Env gave, to the ssh process pid that
// this process started with them: for a chain, its outermost ssh, as shell
// reports it (shell's Options.SSHStarted). On Linux a token then answers
// only an askpass under that very process (pid and start time), at its
// hop's place, through processes that run the same program file as it:
// hop n of N under N-n+1 ssh processes. A program that read the tokens
// from /proc can't ask with them. If pid has not yet shown its exec, Bind
// waits for it (up to 5 s): an ssh is never this program. A token is bound
// once. done voids every token given; on an error they are void already,
// and done only logs.
func (s *Server) Bind(env []string, pid int) (done func(ok bool), err error) {
	var toks []string
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if (k == tokenEnv || strings.HasPrefix(k, tokenEnv+"_")) && !slices.Contains(toks, v) {
			toks = append(toks, v)
		}
	}
	b, err := identify(pid)
	s.mu.Lock()
	var list []*ticket
	for _, tok := range toks {
		switch t := s.tickets[tok]; {
		case t == nil:
			err = errors.Join(err, errors.New("an unknown or used token"))
		case t.bind != nil:
			err = errors.Join(err, errors.New("a token that is bound already"))
		default:
			list = append(list, t)
		}
	}
	if err == nil {
		b.until = time.Now().Add(s.o.TokenLife)
		for _, t := range list {
			t.bind = b
			close(t.bound)
		}
	}
	s.mu.Unlock()
	void := func() {
		for _, t := range list {
			t.cancel()
		}
		for _, tok := range toks {
			s.mu.Lock()
			if t := s.tickets[tok]; t != nil && slices.Contains(list, t) {
				delete(s.tickets, tok)
			}
			s.mu.Unlock()
		}
	}
	if err != nil {
		void()
		return func(bool) {}, fmt.Errorf("secret: bind to process %d: %w", pid, err)
	}
	var once sync.Once
	return func(ok bool) {
		once.Do(func() {
			void()
			s.o.Logf("secret: logins under process %d %s", pid, map[bool]string{true: "worked", false: "failed"}[ok])
		})
	}, nil
}

// hostKeyQuestion is ssh's own question about an unknown host key, as
// OpenSSH writes it. A server's keyboard-interactive prompt reaches askpass
// as "(user@host) ...", so it can't match from its start.
var hostKeyQuestion = regexp.MustCompile(`\AThe authenticity of host '[^\n]*' can't be established` +
	`(\.|\nbut keys of different type are already known for this host\.)\n` +
	`([A-Za-z0-9-]+) key fingerprint is (SHA256:[A-Za-z0-9+/]+=*)\.\n` +
	`(?:(?s:.*)\n)?Are you sure you want to continue connecting \(yes/no/\[fingerprint\]\)\? \z`)

// classify says what a prompt asks. Only ssh's own host-key question, and
// only as a token's first, is a host-key question; any other prompt that
// speaks of yes/no is refused (""), so remote text can't pass for one.
func classify(prompt string, first bool) (kind, fp string) {
	if m := hostKeyQuestion.FindStringSubmatch(prompt); m != nil && first {
		if m[1] != "." {
			return KindNewKeyType, m[3]
		}
		return KindHostKey, m[3]
	}
	if strings.Contains(strings.ToLower(prompt), "yes/no") {
		return "", ""
	}
	return KindSecret, ""
}

func (s *Server) serve(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	pid, err := s.checkPeer(c)
	if err != nil {
		s.o.Logf("secret: refused a connection: %v", err)
		return
	}
	if _, err := c.Write([]byte("+")); err != nil {
		return
	}
	var in call
	if json.NewDecoder(io.LimitReader(c, 16<<10)).Decode(&in) != nil {
		return
	}
	c.SetDeadline(time.Time{})

	// Bind comes just after ssh started; a quick askpass may come first.
	s.mu.Lock()
	t := s.tickets[in.Token]
	var wait time.Duration
	if t != nil {
		wait = min(time.Until(t.until), 2*time.Second)
	}
	s.mu.Unlock()
	if t != nil && bindNeeded {
		select {
		case <-t.bound:
		case <-t.ctx.Done():
		case <-time.After(wait):
		}
	}
	depth, chainErr := 0, error(nil)
	s.mu.Lock()
	b := (*binding)(nil)
	if t != nil {
		b = t.bind
	}
	s.mu.Unlock()
	if b != nil {
		depth, chainErr = checkChain(pid, b) // b's process fields never change
	}

	// A token serves one secret, and before it at most one host-key
	// question, each within TokenLife of the one before.
	s.mu.Lock()
	t = s.tickets[in.Token]
	kind, fp, why := "", "", "an unknown or used token"
	switch {
	case t == nil:
	case bindNeeded && t.bind == nil:
		why = "a token that was not bound to its ssh in time (Bind)"
	case chainErr != nil:
		why = chainErr.Error()
	case depth != 0 && depth != t.depth:
		why = fmt.Sprintf("the askpass of the ssh %d deep, with the token of the one %d deep (hop %d)", depth, t.depth, t.target.Hop)
	case t.busy:
		why = "a second question while one waits"
	case t.expired(time.Now()):
		why = "an expired token"
		delete(s.tickets, in.Token)
	default:
		if kind, fp = classify(in.Prompt, t.asked == 0); kind == "" {
			why = "a prompt that looks like a host-key question but is not ssh's first"
			delete(s.tickets, in.Token)
		}
	}
	if kind != "" {
		t.busy = true
		t.asked++
		if t.bind != nil {
			t.bind.busy++
		}
		if kind == KindSecret {
			delete(s.tickets, in.Token)
		}
	}
	s.mu.Unlock()
	if kind != "" && kind != KindSecret {
		if why = s.confirmHostKey(kind, in.Prompt, t.target); why != "" {
			s.end(t)
			s.void(in.Token)
			kind = ""
		}
	}
	if kind == "" {
		s.o.Logf("secret: refused a question: %s", why)
		return
	}
	q := &Question{Kind: kind, Target: t.target, Prompt: strings.TrimSpace(in.Prompt), Remote: true, Fingerprint: fp}

	// ssh going away ends the question. It sends nothing more, but the
	// newline after its call may still be on the way.
	ctx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	go func() {
		b := make([]byte, 64)
		for {
			n, err := c.Read(b)
			if err != nil || len(bytes.TrimSpace(b[:n])) > 0 {
				break
			}
		}
		cancel()
	}()
	v := s.ask(ctx, q)
	s.end(t)
	if v == nil {
		s.void(in.Token)
		return
	}
	defer clear(v)
	if _, err := c.Write([]byte("ok\n")); err == nil {
		c.Write(v)
	}
}

// end marks t's question over: its life, and that of the tokens bound with
// it, starts again.
func (s *Server) end(t *ticket) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.busy, t.until = false, time.Now().Add(s.o.TokenLife)
	if t.bind != nil {
		t.bind.busy--
		t.bind.until = t.until
	}
}

// ask shows q to the person and waits. The caller zeroes the answer.
func (s *Server) ask(ctx context.Context, q *Question) []byte {
	q.answer = make(chan []byte, 1)
	s.mu.Lock()
	s.next++
	q.ID = fmt.Sprintf("q%d", s.next)
	key := fmt.Sprintf("%s %+v", q.Kind, q.Target)
	now := time.Now()
	recent := slices.DeleteFunc(s.asked[key], func(at time.Time) bool { return now.Sub(at) > time.Hour })
	q.Again = len(recent)
	s.asked[key] = append(recent, now)
	for k, list := range s.asked { // a long-lived server forgets old targets
		if now.Sub(list[len(list)-1]) > time.Hour {
			delete(s.asked, k)
		}
	}
	s.pending[q.ID] = q
	s.mu.Unlock()
	s.o.Logf("secret: %s question %s for %s", q.Kind, q.ID, q.Target)
	s.tell(Event{ID: q.ID, Kind: q.Kind, Target: q.Target, Waiting: true})

	timer := time.NewTimer(s.o.Timeout)
	defer timer.Stop()
	var v []byte
	select {
	case v = <-q.answer:
	case <-ctx.Done():
	case <-timer.C:
	}
	s.mu.Lock()
	delete(s.pending, q.ID)
	select {
	case late := <-q.answer: // came as it ended
		clear(late)
	default:
	}
	s.mu.Unlock()
	s.o.Logf("secret: question %s %s", q.ID, map[bool]string{true: "answered", false: "refused or ended"}[v != nil])
	s.tell(Event{ID: q.ID, Kind: q.Kind, Target: q.Target})
	return v
}

// reply hands an answer, or nil for a refusal, to a waiting question of one
// of the kinds given. The question owns v from then on.
func (s *Server) reply(id string, v []byte, kinds ...string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.pending[id]
	if q == nil || !slices.Contains(kinds, q.Kind) {
		return false
	}
	select {
	case q.answer <- v:
		delete(s.pending, id)
		return true
	default:
		return false
	}
}

// Pending lists the questions that wait for the person, oldest first.
func (s *Server) Pending() []Question {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Question{}
	for _, q := range s.pending {
		out = append(out, *q)
	}
	sort.Slice(out, func(i, j int) bool {
		return len(out[i].ID) < len(out[j].ID) || len(out[i].ID) == len(out[j].ID) && out[i].ID < out[j].ID
	})
	return out
}

func (s *Server) tell(e Event) {
	if s.o.Events != nil {
		s.o.Events(e)
	}
}
