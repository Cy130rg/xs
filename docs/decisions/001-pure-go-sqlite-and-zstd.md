# 001: Pure-Go SQLite and zstd

## Decision

`xs` uses two external modules only:

- `modernc.org/sqlite v1.64.0` (imported exclusively by `internal/index`)
- `github.com/klauspost/compress v1.21.0` (imported exclusively by `internal/raw`)

No other third-party module or `vendor/` directory is used.

## Why

- Pure-Go SQLite compiles cleanly with `CGO_ENABLED=0` across `linux/amd64`,
  `linux/arm64`, and `darwin/arm64` without requiring a C toolchain or system
  SQLite library.
- Standard zstd frames compress quiet session transcripts substantially while
  remaining readable with the standalone `zstd` command-line tool.
- Confining each dependency to a single internal package keeps any future
  replacement localized.
