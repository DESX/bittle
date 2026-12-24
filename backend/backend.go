// Package backend offers models that satisfy host.Model: HTTP, an adapter for
// OpenAI-style chat-completions endpoints, and Fake, a scripted model for
// tests and examples. docs/ARCHITECTURE.md, section 4, is its contract.
package backend

import (
	"fmt"
	"time"
)

// QuotaError says the endpoint refuses work for now.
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
