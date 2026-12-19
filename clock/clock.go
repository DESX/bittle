// Package clock is the one source of time for every timer in the engine. Its
// scale makes timers run faster than real time, so a four-minute watchdog can
// fire in milliseconds in a test.
package clock

import (
	"context"
	"time"
)

// Clock measures time that runs scale times faster than real time.
type Clock struct {
	scale float64
	base  time.Time
}

// New returns a clock. A scale of 0 or less means 1.
func New(scale float64) *Clock {
	if scale <= 0 {
		scale = 1
	}
	return &Clock{scale: scale, base: time.Now()}
}

// Scale returns how many times faster than real time the clock runs.
func (c *Clock) Scale() float64 { return c.scale }

// Now returns scaled time. Use it for durations, with Since.
func (c *Clock) Now() time.Time {
	return c.base.Add(time.Duration(float64(time.Since(c.base)) * c.scale))
}

// Since returns the scaled time passed since t, a value from Now.
func (c *Clock) Since(t time.Time) time.Duration { return c.Now().Sub(t) }

// Wall returns real time. Use it for timestamps that are stored or shown.
func (c *Clock) Wall() time.Time { return time.Now() }

func (c *Clock) real(d time.Duration) time.Duration {
	return time.Duration(float64(d) / c.scale)
}

// NewTimer returns a timer that fires after d of scaled time.
func (c *Clock) NewTimer(d time.Duration) *time.Timer { return time.NewTimer(c.real(d)) }

// Sleep waits for d of scaled time, or until ctx is done.
func (c *Clock) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := c.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
