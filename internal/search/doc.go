// Package search implements read-only queries against the search index:
// filtering, full-text search with cross-room hit counts, recent session
// listings, and loading a single session by full or prefix ID.
//
// This package must never bypass the leave-out check, include worker sessions
// unless explicitly requested, drop untrusted labels, or write to the index.
//
// Test search with `go test ./internal/search`. A file that isn't built yet
// says so in its own comments.
package search
