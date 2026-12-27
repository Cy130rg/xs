// Package agy implements source.Source for agy CLI session transcripts.
// It discovers sessions under ~/.gemini/antigravity-cli using
// brain/ID/.system_generated/logs/transcript_full.jsonl, conversation_summaries.db,
// and history.jsonl.
//
// This package opens only those three paths below the configured root, never
// follows symlinks, and never reads transcript.jsonl, chunks/, preview, or
// search tables. History prompt text is never copied, logged, or returned in
// errors. Each session item places ID/session.json (with "folders" first, null
// when unplaced) before ID/transcript_full.jsonl so Cwds and Parse read only
// those two files through the provided opener.
//
// Test agy with `go test ./internal/source/agy`.
package agy
