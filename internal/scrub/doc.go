// Package scrub removes sensitive values before transcript text is saved or
// indexed. Exact secrets from user-configured files and known key formats are
// scrubbed from both raw copies and the index; looser heuristic guesses are
// applied only to the index.
//
// This package must never log or persist discovered secret values, return
// partially scrubbed output on error, or apply heuristic guessing to raw copies.
//
// Test scrub with `go test ./internal/scrub`.
package scrub
