// Package backend connects the engine to models: the interface a backend
// implements, how an application offers login methods, and the built-in kinds.
package backend

import (
	"context"
	"fmt"
	"math"
	"time"
	"unicode/utf8"

	"github.com/desx/bittle/clock"
)

// Kind is a type of backend. One kind can be connected many times under
// different names.
type Kind struct {
	Name    string
	Label   string
	Options []Field  // what a connection needs, such as a URL
	Methods []Method // ways to log in; empty: no login
	New     func(c Conn) (Backend, error)
}

// Conn is one connection of a kind.
type Conn struct {
	Name    string
	Options map[string]string
	Clock   *clock.Clock
	File    string // the engine's trak file
}

// Method is one way to log in.
type Method struct {
	Name, Label string
	Fields      []Field
	// Do turns what the person typed into a credential.
	Do func(ctx context.Context, c Conn, values map[string]string) (Credential, error)
}

// Field is one value a person fills in.
type Field struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Desc     string   `json:"desc,omitempty"`
	Secret   bool     `json:"secret,omitempty"` // typed into a password box, never logged
	Optional bool     `json:"optional,omitempty"`
	Default  string   `json:"default,omitempty"`
	Words    []string `json:"words,omitempty"` // a choice
}

// Credential is the result of a login. It is held in memory only.
type Credential struct {
	Headers map[string]string // sent with every request by the http kind
	Expires time.Time         // zero: unknown or never
	Note    string            // shown in the login panel
}

// Backend answers conversations.
type Backend interface {
	// Chat sends the conversation and returns the reply. onText gets each
	// piece as it arrives.
	Chat(ctx context.Context, r Request, onText func(string)) (Reply, error)
	// SetCredential gives the backend the credential to use; nil logs out.
	SetCredential(c *Credential)
}

// LoginNeeder is optional for a backend. Without it, a backend whose kind has
// login methods needs a login before it is used.
type LoginNeeder interface {
	// NeedsLogin reports whether Chat can't work until SetCredential is called.
	NeedsLogin() bool
}

// Request is one conversation to continue.
type Request struct {
	Model, Effort string
	Messages      []Message // alternating user and assistant, the last one user
	Meta          Meta
	// Pace gives the characters per second wanted at this moment, 0 for full
	// speed. It may be nil. Only the test kinds follow it.
	Pace func() float64
}

// Message is one side's text. Role is "user" or "assistant".
type Message struct{ Role, Text string }

// Meta says where the request comes from. Every backend gets it; only the test
// kinds use it.
type Meta struct {
	Session  string // such as s12
	Turn     int
	Kind     string // the turn kind
	Message  string // the user's own words in this turn, if any
	Prefix   string // the command prefix
	Document string // compaction: the path to write the session document to
	Marker   string // compaction: the line it must end with
}

// Reply is the model's answer.
type Reply struct {
	Text  string
	Used  int64 // tokens in the context after the reply; 0: not reported
	Limit int64 // the context's size; 0: not known
}

// QuotaError says the backend refuses work for now.
type QuotaError struct {
	Until time.Time // zero: not known
	Msg   string
}

func (e *QuotaError) Error() string {
	if e.Until.IsZero() {
		return "quota: " + e.Msg
	}
	return fmt.Sprintf("quota until %s: %s", e.Until.Local().Format("15:04:05"), e.Msg)
}

// LoginError says the login is missing, wrong or expired.
type LoginError struct{ Msg string }

func (e *LoginError) Error() string { return "login needed: " + e.Msg }

// BuiltIn returns the kinds every engine has.
func BuiltIn() []Kind { return []Kind{Fake(), HTTP(), Replay()} }

// stream hands text to onText at the pace wanted from moment to moment: whole
// at full speed, else character by character.
func stream(ctx context.Context, c *clock.Clock, text string, pace func() float64, onText func(string)) error {
	const tick = 0.01 // seconds: above 100 characters a second, send a few at a time
	for text != "" {
		rate := pace()
		if rate <= 0 {
			onText(text)
			return nil
		}
		n, end := int(math.Max(1, rate*tick)), 0
		for range n {
			_, w := utf8.DecodeRuneInString(text[end:])
			end += w
		}
		onText(text[:end])
		text = text[end:]
		if err := c.Sleep(ctx, time.Duration(float64(n)/rate*float64(time.Second))); err != nil {
			return err
		}
	}
	return nil
}
