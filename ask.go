package bittle

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A run context over SSH may ask for something: a password, a passphrase,
// whether to trust a host key. ssh asks by starting the program named in
// SSH_ASKPASS, which is this same binary; AskpassMain passes the question to
// the engine over a local socket, the page shows it, and the answer goes back
// the same way.

const askpassEnv = "BITTLE_ASKPASS"

type askpassCall struct {
	Token   string `json:"token"`
	Session string `json:"session"`
	Dial    string `json:"dial"` // one connection attempt
	Text    string `json:"text"`
}

// AskpassMain must be the first thing main does. If ssh started this process
// to ask a question, it asks the engine, prints the answer and exits.
// Otherwise it returns at once.
func AskpassMain() {
	env := os.Getenv(askpassEnv)
	if env == "" {
		return
	}
	answer, err := askpass(env, strings.Join(os.Args[1:], " "))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(answer)
	os.Exit(0)
}

func askpass(env, text string) (string, error) {
	f := strings.Fields(env) // address token session dial
	if len(f) != 4 {
		return "", errors.New("bad " + askpassEnv)
	}
	c, err := net.Dial("tcp", f[0])
	if err != nil {
		return "", err
	}
	defer c.Close()
	if err := json.NewEncoder(c).Encode(askpassCall{Token: f[1], Session: f[2], Dial: f[3], Text: text}); err != nil {
		return "", err
	}
	var out struct {
		Answer string
		OK     bool
	}
	if err := json.NewDecoder(c).Decode(&out); err != nil {
		return "", err
	}
	if !out.OK {
		return "", errors.New("cancelled")
	}
	return out.Answer, nil
}

// Ask is a question that waits for a person.
type Ask struct {
	ID      string `json:"id"`
	Session string `json:"session"`
	Text    string `json:"text"`
	Secret  bool   `json:"secret"`
	// CanRemember: the answer may be kept; Held says where.
	CanRemember bool   `json:"canRemember"`
	Held        string `json:"held"`

	answer chan askAnswer
}

type askAnswer struct {
	text     string
	ok       bool
	remember bool
}

type asks struct {
	e     *Engine
	ln    net.Listener
	token string

	mu         sync.Mutex
	next       int
	pending    map[string]*Ask
	remembered map[string]string // context and question -> answer, in memory only
	used       map[string]bool   // dial and question: a remembered answer is tried once
}

func newAsks(e *Engine) (*asks, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("askpass socket: %w", err)
	}
	a := &asks{e: e, ln: ln, token: randomWord(24), pending: map[string]*Ask{}, remembered: map[string]string{}, used: map[string]bool{}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go a.serve(c)
		}
	}()
	return a, nil
}

func (a *asks) close() { a.ln.Close() }

// env is what a local ssh needs to ask through this engine.
func (a *asks) env(session string) []string {
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	out := []string{
		"SSH_ASKPASS=" + self, "SSH_ASKPASS_REQUIRE=force",
		askpassEnv + "=" + strings.Join([]string{a.ln.Addr().String(), a.token, session, randomWord(8)}, " "),
	}
	if os.Getenv("DISPLAY") == "" {
		out = append(out, "DISPLAY=:0") // older versions of ssh ask only then
	}
	return out
}

func (a *asks) serve(c net.Conn) {
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(c)
	var call askpassCall
	if json.NewDecoder(r).Decode(&call) != nil || call.Token != a.token {
		return
	}
	c.SetReadDeadline(time.Time{})
	// ssh going away ends the question.
	ctx, cancel := context.WithCancel(a.e.ctx)
	defer cancel()
	go func() {
		c.Read(make([]byte, 1))
		cancel()
	}()
	text, ok := a.ask(ctx, call)
	json.NewEncoder(c).Encode(map[string]any{"answer": text, "ok": ok})
}

func (a *asks) ask(ctx context.Context, call askpassCall) (string, bool) {
	s, err := a.e.session(call.Session)
	if err != nil {
		return "", false
	}
	low := strings.ToLower(call.Text)
	q := &Ask{Session: call.Session, Text: strings.TrimSpace(call.Text), answer: make(chan askAnswer, 1)}
	q.Secret = !strings.Contains(low, "yes/no") && !strings.Contains(low, "fingerprint")
	if q.CanRemember = q.Secret && s.global("remember") == "on"; q.CanRemember {
		host, _ := os.Hostname()
		q.Held = fmt.Sprintf("in the memory of %s on %s, until it exits", a.e.cfg.App, host)
	}
	key := s.settings()["context"] + "\n" + q.Text
	a.mu.Lock()
	once := call.Dial + "\n" + key
	if old, ok := a.remembered[key]; ok {
		if !a.used[once] {
			a.used[once] = true
			a.mu.Unlock()
			return old, true
		}
		delete(a.remembered, key) // it was refused
	}
	a.next++
	q.ID = "q" + strconv.Itoa(a.next)
	a.pending[q.ID] = q
	a.mu.Unlock()

	s.asking(true)
	a.e.publish(a.event(q, false))
	var ans askAnswer
	select {
	case ans = <-q.answer:
	case <-ctx.Done():
	}
	a.mu.Lock()
	delete(a.pending, q.ID)
	if ans.ok && ans.remember && q.CanRemember {
		a.remembered[key] = ans.text
		a.used[once] = true
	}
	a.mu.Unlock()
	a.e.publish(a.event(q, true))
	s.asking(false)
	return ans.text, ans.ok
}

func (a *asks) event(q *Ask, gone bool) Event {
	ev := Event{"type": "ask", "id": q.ID, "session": q.Session, "text": q.Text, "secret": q.Secret, "canRemember": q.CanRemember, "held": q.Held}
	if gone {
		ev["gone"] = true
	}
	return ev
}

// Asks lists the questions that wait for an answer.
func (e *Engine) Asks() []Ask {
	e.asks.mu.Lock()
	defer e.asks.mu.Unlock()
	out := []Ask{}
	for _, q := range e.asks.pending {
		out = append(out, *q)
	}
	return out
}

func (a *asks) reply(id string, ans askAnswer) error {
	a.mu.Lock()
	q := a.pending[id]
	a.mu.Unlock()
	if q == nil {
		return fmt.Errorf("no question %q is waiting", id)
	}
	select {
	case q.answer <- ans:
		return nil
	default:
		return fmt.Errorf("question %s has an answer already", id)
	}
}

func (a *asks) forget() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.remembered)
	a.remembered = map[string]string{}
	return n
}
