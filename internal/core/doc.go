// Package core defines the shared domain types, session identifiers, notice
// text, and sentinel errors used across xs. Every other package speaks in these
// types so data flows from sources through storage and indexing to search
// output without translation layers.
//
// This package must never perform I/O or depend on external modules, os, net,
// or database/sql. Keeping core pure guarantees that types and rules remain
// fast, portable, and safe to import anywhere.
//
// Test core with `go test ./internal/core`. Its tests cover SessionID
// formatting and parsing, the core import restrictions, and the repo-wide
// single-importer rules for SQLite, zstd, and direct file creation.
package core
