package timer

import (
	"context"
	"errors"
)

// ErrUnsupported is returned when the host operating system has no timer
// integration in this build.
var ErrUnsupported = errors.New("timer unsupported on this operating system")

// Timer manages the periodic background trigger that runs xs collect.
type Timer interface {
	Install(ctx context.Context) error
}

// Supported reports whether tm can work on this system, as far as it knows
// before Install.
func Supported(tm Timer) bool {
	s, ok := tm.(interface{ Supported() bool })
	return !ok || s.Supported()
}

// Describe returns the setup description line supplied by tm, or "" if tm does
// not implement Describe.
func Describe(tm Timer) string {
	if d, ok := tm.(interface{ Describe() string }); ok {
		return d.Describe()
	}
	return ""
}
