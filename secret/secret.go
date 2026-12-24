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
	"strings"
	"sync"
	"time"
)

const (
	socketEnv = "BITTLE_ASKPASS_SOCKET"
	tokenEnv  = "BITTLE_ASKPASS_TOKEN"
	maxValue  = 4096
)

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
	if !askpass(path, os.Getenv(tokenEnv), prompt, os.Stdout) {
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
	Hop     int    `json:"hop"`     // which hop of a chain; 1 is the first
	Purpose string `json:"purpose"` // such as "run context of session 3"
}

func (t Target) String() string {
	s := t.User + "@" + t.Host
	if t.Port != 0 && t.Port != 22 {
		s += fmt.Sprintf(":%d", t.Port)
	}
	if t.Purpose != "" {
		s += " (" + t.Purpose + ")"
	}
	return s
}

// Kinds of question.
const (
	KindSecret     = "secret"     // a password, passphrase or code
	KindHostKey    = "hostkey"    // ssh asks whether to trust an unknown key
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
	Dir     string                           // where the socket's folder is made; "" is the temp dir
	Timeout time.Duration                    // how long a question waits; 0 is 5 minutes
	Logf    func(format string, args ...any) // never given a value
	Events  func(Event)
}

type ticket struct {
	target  Target
	ctx     context.Context
	cancel  context.CancelFunc
	hostKey bool // a host-key question was asked already
	busy    bool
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
	subs    map[chan Event]bool
}

// New listens on a unix socket, mode 0600, in a fresh folder of mode 0700.
func New(o Options) (*Server, error) {
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Minute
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
		tickets: map[string]*ticket{}, pending: map[string]*Question{}, subs: map[chan Event]bool{}}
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
// environment. Call done when that ssh has ended; it voids the token and
// ends a question that still waits.
func (s *Server) Env(t Target) (env []string, done func(ok bool)) {
	b := make([]byte, 32)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.tickets[tok] = &ticket{target: t, ctx: ctx, cancel: cancel}
	s.mu.Unlock()
	env = []string{"SSH_ASKPASS=" + s.self, "SSH_ASKPASS_REQUIRE=force", socketEnv + "=" + s.path, tokenEnv + "=" + tok}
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

var fingerprint = regexp.MustCompile(`SHA256:[A-Za-z0-9+/=]+`)

func (s *Server) serve(c net.Conn) {
	defer c.Close()
	if err := checkPeer(c); err != nil {
		s.o.Logf("secret: refused a connection: %v", err)
		return
	}
	c.SetDeadline(time.Now().Add(10 * time.Second))
	var in call
	if json.NewDecoder(io.LimitReader(c, 16<<10)).Decode(&in) != nil {
		return
	}
	c.SetDeadline(time.Time{})
	q := &Question{Kind: KindSecret, Prompt: strings.TrimSpace(in.Prompt), Remote: true}
	if strings.Contains(strings.ToLower(q.Prompt), "yes/no") {
		q.Kind, q.Fingerprint = KindHostKey, fingerprint.FindString(q.Prompt)
	}

	// A token serves one secret, and before it at most one host-key question.
	s.mu.Lock()
	t := s.tickets[in.Token]
	if t != nil && !t.busy && !(q.Kind == KindHostKey && t.hostKey) {
		t.busy, t.hostKey = true, t.hostKey || q.Kind == KindHostKey
		if q.Kind == KindSecret {
			delete(s.tickets, in.Token)
		}
	} else {
		t = nil
	}
	s.mu.Unlock()
	if t == nil {
		s.o.Logf("secret: refused a question with an unknown or used token")
		return
	}
	q.Target = t.target

	// ssh going away ends the question.
	ctx, cancel := context.WithCancel(t.ctx)
	defer cancel()
	go func() {
		c.Read(make([]byte, 1))
		cancel()
	}()
	v := s.ask(ctx, q)
	s.mu.Lock()
	t.busy = false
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

// reply hands an answer, or nil for a refusal, to a waiting question. The
// question owns v from then on.
func (s *Server) reply(id string, v []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.pending[id]
	if q == nil {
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

// Pending lists the questions that wait for the person.
func (s *Server) Pending() []Question {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Question{}
	for _, q := range s.pending {
		out = append(out, *q)
	}
	return out
}

func (s *Server) tell(e Event) {
	if s.o.Events != nil {
		s.o.Events(e)
	}
	s.mu.Lock()
	for ch := range s.subs {
		select {
		case ch <- e:
		default: // a slow reader refetches the list anyway
		}
	}
	s.mu.Unlock()
}
