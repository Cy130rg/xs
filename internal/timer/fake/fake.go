package fake

import (
	"context"
	"fmt"
	"sync"

	"xs/internal/timer"
)

// Compile-time check that *Timer satisfies timer.Timer.
var _ timer.Timer = (*Timer)(nil)

// Timer is an in-memory implementation of timer.Timer for tests.
type Timer struct {
	mu        sync.Mutex
	installed bool
}

// New returns a new in-memory Timer in the uninstalled state.
func New() *Timer {
	return &Timer{}
}

// Install marks the fake timer as installed.
func (t *Timer) Install(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("fake timer install: %w", err)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.installed = true
	return nil
}

// Installed reports whether Install has succeeded.
func (t *Timer) Installed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.installed
}
