// Package rooms resolves a session's room path from its working directories
// using git project roots, user-configured root/marker rules, or the folder
// path itself. Resolve uses MainCheckout to map linked git worktrees back to
// their main checkout. Match resolves partial room queries against known room
// paths and bare worker names, returning close suggestions when no room fits.
// Below reports whether a folder is an ancestor or below it, asking the disk
// about case only on systems where the disk may ignore case.
//
// This package must never hardcode machine-specific folder trees or assume a
// single fixed workspace layout.
//
// Test rooms with `go test ./internal/rooms`.
package rooms
