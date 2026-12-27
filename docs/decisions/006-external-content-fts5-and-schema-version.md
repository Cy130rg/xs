# 006: External-Content FTS5, Secure Delete, and Schema Version Check

## Decision

Full-text search uses an external-content FTS5 virtual table (`turns_fts`)
backed by `turns` and synchronized by insert/update/delete triggers. Both
SQLite `PRAGMA secure_delete = 1` and FTS5 `secure-delete = 1` are enabled on
the database.

`index.Open` opens the file read-write, so SQLite can roll back a journal left
by a killed writer, and checks `meta.schema_version` before xs writes anything.
Newer or unknown versions return `ErrNewerIndex` and older versions return
`ErrOldIndex`, leaving the database file byte-for-byte unchanged when there is
no such journal.

## Why

External content avoids duplicating transcript text in the index file. Enabling
both secure-delete settings ensures deleted turns and scrubbed secrets are
actually zeroed out of database pages rather than lingering in free space.
Checking the version before the first write guarantees an older or mismatched
binary never corrupts a newer index.
