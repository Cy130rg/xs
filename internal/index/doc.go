// Package index manages the SQLite search index, its schema, and its full-text
// virtual table. It opens databases with private 0600 permissions, rollback
// journaling (never WAL), a 30-second busy timeout, and both SQLite and FTS5
// secure-delete enabled.
//
// This package is the only package permitted to import modernc.org/sqlite. It
// must never enable WAL mode, modify a database file whose schema version is
// older, newer, or unknown, or acquire the command lock itself.
//
// Test index with `go test -race ./internal/index`. Its tests verify FTS5
// triggers, 0600 file modes, non-WAL journaling, persistent secure-delete,
// zero-byte leftover deletion via testkit.NoSecretIn, and untouched version
// mismatch files.
package index
