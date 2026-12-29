// Package worker implements source.Source for generic session-format drop
// folders using the line-delimited JSON format documented in
// docs/session-format.md.
//
// This package must never trust files inside the drop folder: it refuses links,
// caps file size at MaxFileSize, ignores compressed archives, and takes the
// unattended trust mark and session ID prefix strictly from settings.
package worker
