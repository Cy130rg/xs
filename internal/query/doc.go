// Package query normalizes model filter strings and compiles user search words
// (including punctuation, quotes, AND/OR/NOT, and prefix wildcards) into safe
// FTS5 query expressions.
//
// This package must never pass raw unsanitized user input to FTS5 or perform
// database or filesystem I/O.
//
// Test query with `go test ./internal/query`.
package query
