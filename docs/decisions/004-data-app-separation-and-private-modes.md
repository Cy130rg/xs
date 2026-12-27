# 004: Data/App Separation and Private Permissions

## Decision

Program binaries, user settings (`$XDG_CONFIG_HOME/xs`), and stored data
(`$XDG_DATA_HOME/xs`) live in three separate directories. Every directory
created by `xs` has mode `0700` and every file has mode `0600` regardless of the
process umask. All production file and folder creation goes through
`internal/fsx`.

## Why

Transcripts can contain sensitive project context and accidental secrets.
Separating program, settings, and data ensures upgrades never touch user
history, and centralizing file creation guarantees private permissions, atomic
writes, and symlink/FIFO safety everywhere.
