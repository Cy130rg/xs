//go:build !linux && !darwin

package testkit

import (
	"os"
	"testing"
)

// Terminal fails the test: there is no terminal for tests on this system yet.
func Terminal(t testing.TB, _ string) *os.File {
	t.Helper()
	t.Fatal("no terminal for tests on this system")
	return nil
}
