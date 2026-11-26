package clock

import (
	"sync"
	"time"
)

// Clock abstracts wall-clock access so stateful runtime code can be tested
// without real sleeps.
type Clock interface {
	Now() time.Time
	Since(time.Time) time.Duration
}

// System delegates to the real wall clock.
type System struct{}

func (System) Now() time.Time {
	return time.Now()
}

func (System) Since(t time.Time) time.Duration {
	return time.Since(t)
}

// Fake is a controllable clock for tests.
type Fake struct {
	mu  sync.RWMutex
	now time.Time
}

func NewFake(start time.Time) *Fake {
	return &Fake{now: start}
}

func (c *Fake) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *Fake) Since(t time.Time) time.Duration {
	return c.Now().Sub(t)
}

func (c *Fake) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}
