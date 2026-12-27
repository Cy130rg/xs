// Package fsx owns all private file and directory creation in xs. It enforces
// 0700 directories and 0600 files regardless of umask, performs atomic writes
// and offset-based repairs, lists leftover temp files, and opens regular files
// strictly below a root without following symlinks or blocking on special files.
//
// This package must never follow symlinks below a caller-supplied root, leave
// behind temporary files on error, or widen permissions of existing files.
// AppendText alone follows a link, to the person's own file.
// Other production packages must not call os.Create, os.OpenFile, os.WriteFile,
// os.Mkdir, or os.MkdirAll directly (except internal/index for its database).
//
// Test fsx with `go test -race ./internal/fsx`. Its tests verify modes under
// umask 0 and 0077, rollback on failed atomic writes, offset truncation in
// AppendAt, leftover discovery, and refusal of symlinks, FIFOs, and `../x`.
package fsx
