//go:build !linux && !darwin

package timer

import (
	"context"
	"fmt"
)

// Other is the Timer implementation for operating systems without systemd or
// launchd timer support. Install returns ErrUnsupported.
type Other struct{}

// System returns the default Timer for the current operating system.
func System() Timer {
	return Other{}
}

// Supported reports that there is no timer here.
func (Other) Supported() bool { return false }

// Install always returns ErrUnsupported on operating systems that are neither
// Linux nor macOS.
func (Other) Install(ctx context.Context) error {
	return fmt.Errorf("timer install: %w", ErrUnsupported)
}
