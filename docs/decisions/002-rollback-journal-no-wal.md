# 002: Rollback Journal, Never WAL

## Decision

The search index uses SQLite rollback journaling (`PRAGMA journal_mode = DELETE`)
with a 30-second busy timeout, and never enables Write-Ahead Logging (WAL).

## Why

When a rebuilt index file is atomically swapped into place, WAL readers opened
around the swap can silently observe zero hits with no error. Rollback
journaling with a generous busy timeout avoids stale WAL sidecar state and lets
a subsequent open recover cleanly from an interrupted writer.
