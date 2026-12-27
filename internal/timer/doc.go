// Package timer defines the interface for installing the periodic collection
// schedule. On Linux it installs the systemd user timer; on macOS it installs
// the launchd user agent; on other operating systems it returns ErrUnsupported.
//
// This package must never require root privileges, modify an owner's drop-in
// overrides, or run shell commands on other operating systems.
//
// Test timer with `go test ./internal/timer` and exercise callers against the
// working in-memory implementation in `internal/timer/fake`.
package timer
