// Package testkit provides test helpers shared across xs tests: isolated
// home and XDG directories, a controllable clock, a made-up Claude Code
// transcript tree, and a full-byte scanner that verifies erased text is gone.
//
// This package must never be imported by production code or perform any network
// I/O. Every fixture uses made-up names, folders, and synthetic content.
//
// Test testkit itself with `go test ./internal/testkit`. Other packages import
// it from their `*_test.go` files and call `testkit.Env(t)` before touching
// user configuration or data paths.
package testkit
