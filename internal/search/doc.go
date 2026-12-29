// Package search implements read-only queries against the search index:
// filtering, full-text search with cross-folder and hidden-source hit counts,
// recent session listings, and loading a single session by full or prefix ID.
//
// This package must never bypass the leave-out check, include hidden sources
// in plain searches or counts, drop unattended labels, or write to the index.
//
// Test search with `go test ./internal/search`. A file that isn't built yet
// says so in its own comments.
package search
