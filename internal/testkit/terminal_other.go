//go:build !linux && !darwin

package testkit

import (
	"os"
	"testing"
)

// OpenTerminal fails the test: there is no terminal for tests on this system yet.
func OpenTerminal(t testing.TB) (keys, term *os.File) {
	t.Helper()
	t.Fatal("no terminal for tests on this system")
	return nil, nil
}
