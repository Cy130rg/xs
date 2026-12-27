// Package source defines the interface shared by all session sources and the
// Opener callback that lets readers parse from either a source folder or xs's
// own raw copy without knowing where the bytes live.
//
// This package must never inspect files on disk, assume a particular transcript
// layout, or trust source metadata written inside a transcript file.
//
// Test source with `go test ./internal/source` and exercise the full contract
// through `internal/source/fake`, which implements Source purely in memory.
package source
