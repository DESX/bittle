// Package secret lets a person type a password, a passphrase or a one-time
// code for ssh, and decide on host keys, without the value passing through
// anything but this process's memory and the waiting ssh.
//
// ssh runs the application's own binary as SSH_ASKPASS. Main, called first in
// main, sees that, asks the Server over a private unix socket with a one-time
// token, and prints the answer for ssh. The Server shows the question to the
// person through its Handler and widget.
package secret

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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
func Main() {
	path := os.Getenv(socketEnv)
	if path == "" {
		return
	}
	prompt := ""
	if len(os.Args) > 1 {
		prompt = os.Args[1]
	}
	if !askpass(path, os.Getenv(tokenName(os.Getenv(HopEnv))), prompt, os.Stdout) {
		os.Exit(1)
	}
	os.Exit(0)
}

func askpass(path, token, prompt string, out io.Writer) bool {
	c, err := net.Dial("unix", path)
	if err != nil {
		return false
	}
	defer c.Close()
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
	Old         string `json:"old,omitempty"` // a changed key's old fingerprint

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
	// to the first, and from the end of one to the next. 0 is 1 minute. Make
	// it at least ssh's ConnectTimeout, once for each hop of a chain.
	TokenLife time.Duration
	Logf      func(format string, args ...any) // never given a value
	Events    func(Event)                      // for web's event stream; the widget polls without it
}

type ticket struct {
	target Target
	depth  int // how many ssh processes its askpass has above it, its own included
	ctx    context.Context
	cancel context.CancelFunc
	until  time.Time // the next question must come before this
	asked  int       // questions so far
	busy   bool
}

// Server holds the socket, the tokens and the waiting questions.
type Server struct {
	o    Options
	dir  string
	path string
	ln   net.Listener
	self string

	mu      sync.Mutex
	next    int
	tickets map[string]*ticket
	pending map[string]*Question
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
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(o.Dir, "bittle-secret-") // 0700
	if err != nil {
		return nil, err
	}
	s := &Server{o: o, dir: dir, path: filepath.Join(dir, "s"), self: self,
		tickets: map[string]*ticket{}, pending: map[string]*Question{}}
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
	return s, nil
}

// Close stops listening, ends every question and removes the folder.
func (s *Server) Close() error {
	err := s.ln.Close()
	s.mu.Lock()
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
// the hop's own, and each ssh's askpass picks its hop's by HopEnv. A token
// serves only the ssh at its hop's place in the chain (see checkPeer). Call done once the login is known to have worked or failed,
// and at the latest when that ssh has ended: it voids the token and ends a
// question that still waits. A token that is not used within
// Options.TokenLife is void too.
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
	s.tickets[tok] = &ticket{target: t, depth: depth, ctx: ctx, cancel: cancel, until: time.Now().Add(s.o.TokenLife)}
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

// hostKeyQuestion is ssh's own question about an unknown host key, as
// OpenSSH writes it. A server's keyboard-interactive prompt reaches askpass
// as "(user@host) ...", so it can't match from its start.
var hostKeyQuestion = regexp.MustCompile(`\AThe authenticity of host '[^\n]*' can't be established` +
	`(\.|\nbut keys of different type are already known for this host\.)\n` +
	`[A-Za-z0-9-]+ key fingerprint is (SHA256:[A-Za-z0-9+/]+=*)\.\n` +
	`(?:(?s:.*)\n)?Are you sure you want to continue connecting \(yes/no/\[fingerprint\]\)\? \z`)

// classify says what a prompt asks. Only ssh's own host-key question, and
// only as a token's first, is a host-key question; any other prompt that
// speaks of yes/no is refused (""), so remote text can't pass for one.
func classify(prompt string, first bool) (kind, fp string) {
	if m := hostKeyQuestion.FindStringSubmatch(prompt); m != nil && first {
		if m[1] != "." {
			return KindNewKeyType, m[2]
		}
		return KindHostKey, m[2]
	}
	if strings.Contains(strings.ToLower(prompt), "yes/no") {
		return "", ""
	}
	return KindSecret, ""
}

func (s *Server) serve(c net.Conn) {
	defer c.Close()
	depth, err := checkPeer(c)
	if err != nil {
		s.o.Logf("secret: refused a connection: %v", err)
		return
	}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	var in call
	if json.NewDecoder(io.LimitReader(c, 16<<10)).Decode(&in) != nil {
		return
	}
	c.SetDeadline(time.Time{})

	// A token serves one secret, and before it at most one host-key
	// question, each within TokenLife of the one before.
	s.mu.Lock()
	t := s.tickets[in.Token]
	kind, fp, why := "", "", "an unknown or used token"
	switch {
	case t == nil:
	case depth != 0 && depth != t.depth:
		why = fmt.Sprintf("the askpass of the ssh %d deep, with the token of the one %d deep (hop %d)", depth, t.depth, t.target.Hop)
	case t.busy:
		why = "a second question while one waits"
	case time.Now().After(t.until):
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
		if kind == KindSecret {
			delete(s.tickets, in.Token)
		}
	}
	s.mu.Unlock()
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
	s.mu.Lock()
	t.busy, t.until = false, time.Now().Add(s.o.TokenLife)
	s.mu.Unlock()
	if v == nil {
		s.void(in.Token)
		return
	}
	defer clear(v)
	if _, err := c.Write([]byte("ok\n")); err == nil {
		c.Write(v)
	}
}

// ask shows q to the person and waits. The caller zeroes the answer.
func (s *Server) ask(ctx context.Context, q *Question) []byte {
	q.answer = make(chan []byte, 1)
	s.mu.Lock()
	s.next++
	q.ID = fmt.Sprintf("q%d", s.next)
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
