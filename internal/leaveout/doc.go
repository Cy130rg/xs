// Package leaveout decides whether a session belongs to an excluded folder
// and persists the list of folders the owner chose to leave out. Once a folder
// is left out, deleting its marker or directory must not bring it back without
// an explicit undo. Exclude and Readmit implement the owner-facing leave-out
// and readmit flows under a held lock.
//
// This package must never treat an unknown folder state as allowed, copy or
// index excluded sessions, or expose excluded sessions in search counts.
//
// Test leaveout with `go test ./internal/leaveout`.
package leaveout
