// Package cmd implements xs's command handlers, output formatting, and source
// wiring. Each command parses its own flags with the standard flag package,
// calls one domain package, formats text or --json with the mandatory notice,
// and returns an exit code (0 ok, 1 none or error, 2 wrong use).
//
// This package must never print unsanitized terminal control sequences from old
// transcripts, allow transcript text to imitate xs's own notice or labels, or
// let lower-level packages acquire the command lock on its behalf.
//
// Test cmd with `go test -race ./internal/cmd`. Tests cover output
// sanitization and label framing in print.go, source construction, and the
// implemented command handlers.
package cmd
