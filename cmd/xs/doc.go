// Command xs keeps a local copy of AI session transcripts and searches them.
// main.go holds only the command table and dispatches directly to internal/cmd;
// any argument list whose first word is not a command name routes to search.
//
// This package must never implement command logic, parse command-specific
// flags, touch the data directory directly, or guess at misspelled commands.
//
// Test cmd/xs with `go test ./cmd/xs`. Tests cover no-arg exit 2, help exit 0,
// `where --json`, `version`, `where --nosuchflag` exit 2, and command routing.
package main
