# 008: Grok Sessions, Three-File Allowlist, and Unplaced Subagents

## Decision

The Grok source reads sessions under `~/.grok/sessions` and opens only three
files: `chat_history.jsonl`, `updates.jsonl`, and `summary.json`. Symlinks are
never followed. Placement checks both the percent-decoded folder path and
`info.cwd` in `summary.json`; a missing or invalid `summary.json`, or a missing
`info.cwd`, leaves the session `unplaced`. Sessions whose `session_kind` is
`subagent` are always `unplaced` and therefore left out.

## Why

`~/.grok` also holds credentials (`auth.json`) and other files unrelated to
transcripts, so a strict three-file allowlist prevents accidental exposure.
Grok subagent sessions do not record their parent session, so `xs` cannot tell
whether the parent ran in a left-out folder; marking them `unplaced` fails
closed while their result remains in the parent session.
