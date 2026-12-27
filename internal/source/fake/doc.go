// Package fake provides an in-memory implementation of source.Source for tests.
// It stores serialized session records and behaves like a real source: List
// returns items newest first, Open returns file bytes, and Cwds and Parse read
// exclusively through the Opener supplied by the caller.
//
// This package must never touch the filesystem or network, and must never be
// imported by production code outside tests.
//
// Test fake with `go test -race ./internal/source/fake` to verify newest-first
// listing, file opening, cwd extraction, unplaced handling, and subagent parsing.
package fake
