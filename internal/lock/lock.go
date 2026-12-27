package lock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"xs/internal/fsx"
)

// ErrBusy is returned when the exclusive lock cannot be acquired before the
// caller's wait duration expires.
var ErrBusy = errors.New("lock busy")

// LockFileName is the filename created inside the data directory to hold the
// advisory flock.
const LockFileName = "xs.lock"

// Held proves that the caller holds the exclusive lock for mutating raw copies
// or the search index. Functions below the command layer accept *Held and
// never call Take themselves.
type Held struct {
	mu   sync.Mutex
	file *os.File
	path string
}

// Path returns the path of the held lock file.
func (h *Held) Path() string {
	if h == nil {
		return ""
	}
	return h.path
}

// Release unlocks and closes the lock file. Calling Release more than once
// is safe and returns nil after the first release.
func (h *Held) Release() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	f := h.file
	h.file = nil
	h.mu.Unlock()
	if f == nil {
		return nil
	}
	unlockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	closeErr := f.Close()
	if unlockErr != nil {
		return fmt.Errorf("unlock %s: %w", h.path, unlockErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close lock %s: %w", h.path, closeErr)
	}
	return nil
}

// Take acquires the exclusive lock in dir, waiting up to wait before returning
// ErrBusy. If ctx is canceled before the lock is acquired, Take returns ctx.Err().
func Take(ctx context.Context, dir string, wait time.Duration) (*Held, error) {
	if dir == "" {
		return nil, fmt.Errorf("take lock: empty directory")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("take lock: %w", err)
	}
	if err := fsx.MkdirPrivate(dir); err != nil {
		return nil, fmt.Errorf("take lock: %w", err)
	}
	lockPath := filepath.Join(dir, LockFileName)
	f, err := fsx.OpenPrivate(lockPath)
	if err != nil {
		return nil, fmt.Errorf("take lock: %w", err)
	}

	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return &Held{file: f, path: lockPath}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, fmt.Errorf("take lock %s: %w", lockPath, err)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			_ = f.Close()
			return nil, fmt.Errorf("take lock %s: %w", lockPath, ErrBusy)
		}
		step := 25 * time.Millisecond
		if remaining < step {
			step = remaining
		}
		timer := time.NewTimer(step)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = f.Close()
			return nil, fmt.Errorf("take lock %s: %w", lockPath, ctx.Err())
		case <-timer.C:
		}
	}
}
