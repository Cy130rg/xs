// Package claude implements source.Source for Claude Code JSONL transcripts.
// It discovers sessions and subagents inside a configured projects folder and
// parses them into core.Session values.
//
// This package must never open sign-in or credential files, assume a fixed home
// path, or fail on unknown record types (it counts them in Session.Skipped).
//
// Test claude with `go test ./internal/source/claude`.
package claude
