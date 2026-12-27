// Package grok implements source.Source for Grok CLI session transcripts.
// It discovers sessions inside a configured sessions folder (ENCODED-FOLDER/ID/)
// and parses them into core.Session values.
//
// This package opens only chat_history.jsonl, updates.jsonl, and summary.json,
// never follows symlinks, and never opens auth.json or other files under ~/.grok.
// Subagent sessions and sessions with missing or invalid summary.json or missing
// info.cwd are marked unplaced. Unknown or broken chat_history.jsonl lines are
// counted in Session.Skipped.
//
// Test grok with `go test ./internal/source/grok`.
package grok
