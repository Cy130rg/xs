// Package fake provides an in-memory implementation of timer.Timer for tests.
// It tracks whether the timer has been installed without interacting with
// systemd or the filesystem.
//
// This package must never execute external commands, write unit files, or be
// imported by production code outside tests.
//
// Test fake with `go test -race ./internal/timer/fake`.
package fake
