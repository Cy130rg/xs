// Package worker implements source.Source for generic container worker drop
// folders using the line-delimited JSON format documented in
// docs/worker-format.md.
//
// This package must never trust files inside the drop folder: it refuses links,
// caps file size at MaxFileSize, ignores compressed archives, and takes the
// worker trust mark and session ID prefix strictly from settings.
package worker
