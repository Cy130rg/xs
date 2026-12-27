# 009: agy Sessions, Read-Only List Access, and Virtual `session.json`

## Decision

The agy source reads sessions under `~/.gemini/antigravity-cli` and opens only
three paths below it: `brain/ID/.system_generated/logs/transcript_full.jsonl`,
`conversation_summaries.db`, and `history.jsonl`. Symlinks are never followed.

`conversation_summaries.db` is opened only through
`internal/index.OpenSQLiteReadOnly` (`mode=ro`, `query_only(1)`, 5-second busy
timeout, no `immutable`, URI-escaped path). `preview` and search tables are
never read. A session's placement includes every URI in `workspace_uris` and
every ancestor's folders via `parent_conversation_id`,
`spawner_conversation_id`, or `conversation_parents`; invalid URIs, empty or
broken JSON, missing sessions, missing named parents, and cycles fail closed as
`unplaced`.

For each session, `List` synthesizes `ID/session.json` with `folders` as its
first key (`null` when unplaced), `title`, and `typed` (true when
`history.jsonl` names the session in `conversationId`; prompt text is never
copied or logged). `ID/session.json` is listed before `ID/transcript_full.jsonl`
so an interrupted copy never pairs new turns with old folders, and `xs rebuild`
keeps placement even after agy's folder is removed.

## Why

agy transcripts do not record working directories, so placement must come from
`conversation_summaries.db`. Opening it read-only without `immutable` reads
uncheckpointed WAL entries without mutating agy's database, while refusing
symlinks and ignoring `transcript.jsonl`, `chunks/`, `preview`, search tables,
and `history.jsonl` text limits exposure to only what indexing needs.
