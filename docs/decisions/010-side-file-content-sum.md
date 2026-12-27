# 010: Whole-File Content Sum for Side Files and Synthesized Metadata

## Decision

`source.File` carries an optional `Sum` field holding the lowercase hex SHA-256
of the file's content before scrubbing. Only files synthesized by a source set
it—currently `session.json` in `internal/source/agy`. Transcript files and all
other sources leave `Sum` empty.

`raw.FileProgress` carries `Sum` (`json:"sum,omitempty"`), written by
`copySide` for every side file from the whole content as read from the source,
before scrubbing. `copySide` treats a side file as unchanged only when its
recorded `Sum` is non-empty and matches; saved states without `Sum` are copied
once to populate it, without bumping any state or index version.

`collect`'s `upToDate` checks `Sum` first for any file that supplies one,
before consulting `Seen` or file sizes. Files without `Sum` continue to be
compared by `Seen` and `SourceOffset`.

## Why

Previously, `upToDate` checked only file sizes and the session timestamp, and
`copySide` checked only the length and the first 4,096 bytes. When agy's
SQLite list moved a session to a different folder of the same length (or
changed only the tail of a folder list longer than 4,096 bytes) without
touching the transcript, `xs` saw no change—allowing a session moved into a
left-out folder to remain searchable, including after `xs rebuild`. Comparing
the whole-file SHA-256 of synthesized metadata and side files closes that gap
without hashing transcripts or changing on-disk schema versions.
