// Package lock provides the single advisory lock that serializes every
// command modifying the raw session store or the search index. Only a command
// acquires the lock; lower-level packages accept a *Held proof argument.
//
// This package must never be called recursively by helper functions inside
// collect, pack, or rescrub, because those functions already run while the
// caller holds the lock. It must not create files directly; it delegates file
// creation to internal/fsx.
//
// Test lock with `go test -race ./internal/lock`. Its tests spawn a helper
// subprocess to confirm waiting until ErrBusy, automatic release when the
// holder process is killed, and non-blocking execution with a Held token.
package lock
