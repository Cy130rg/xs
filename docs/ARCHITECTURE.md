# xs Architecture

`xs` keeps a private local copy of a person's AI session transcripts on their
own machine and provides fast full-text search over them. It is a single Go
binary with no server, no account, and no network calls.

## Package Map

| Package | Responsibility |
| --- | --- |
| `cmd/xs` | Command table and dispatch (non-command first words route to `search`) |
| `internal/core` | Domain types (`Session`, `Turn`, `SessionID`, `Role`, `Kind`, `Hit`, `SessionSummary`), `Notice` |
| `internal/fsx` | Sole creator of private files (`0600`) and folders (`0700`), atomic writes, `AppendAt`, `Leftovers`, symlink/FIFO-safe `OpenRegular` |
| `internal/lock` | Single advisory lock (`xs.lock`) acquired only by commands |
| `internal/config` | Program, settings, and data folders plus JSON settings with strict unknown-key rejection |
| `internal/index` | SQLite index and FTS5 schema (sole SQLite importer): `Open`/`OpenRead`, `OpenSQLiteReadOnly`, schema version checks, `WriteSession`, `RemoveSession`, `FormatTime`/`ParseTime` |
| `internal/source` | `Source` interface, `Item`, `File`, `Opener` |
| `internal/source/fake` | In-memory `Source` implementation for tests |
| `internal/source/claude` | Claude Code JSONL transcript and subagent reader |
| `internal/source/agy` | agy CLI session reader (`transcript_full.jsonl`, `conversation_summaries.db`, `history.jsonl`) |
| `internal/source/grok` | Grok CLI session transcript reader (`chat_history.jsonl`, `updates.jsonl`, `summary.json`) |
| `internal/source/worker` | Untrusted container worker drop-folder reader (validates paths, size cap, ignores links and archives) |
| `internal/timer` | `Timer` interface with optional `Supported`/`Describe`, Linux systemd user unit installer, macOS launchd user agent installer, shared program-path resolution, other `ErrUnsupported` |
| `internal/timer/fake` | In-memory `Timer` implementation for tests |
| `internal/raw` | Raw copy storage, `state/` progress files, `Open`, `Rewrite`, `Remove`, and zstd pack/unpack (sole `klauspost/compress` importer) |
| `internal/scrub` | Known key patterns, exact user secrets from secret files, rules version, and index-only heuristic guesses |
| `internal/leaveout` | Excluded folder judgment (`.xs-leave-out` markers and persistent list), `Exclude`/`Readmit`/`List`, and git worktree checks |
| `internal/rebuild` | Parse and scrub sessions from raw copies (`Sessions`/`Item`) and build/swap a fresh index beside the active one (`Run`) |
| `internal/rooms` | Room resolution (git roots, `MainCheckout`, `ResolveLinks`, custom rules) and room-name matching |
| `internal/query` | Model filter normalization/matching and safe FTS5 query compilation |
| `internal/collect` | Orchestrate rules/secret-change rescrubbing (`collect.json` fingerprint), copy, scrub, index, and pack under caller lock |
| `internal/search` | Filter validation, room resolution with left-out checks, full-text search, recent list, and session show |
| `internal/forget` | Erase sessions by ID or folder across all storage forms and record forgotten IDs |
| `internal/setup` | Interactive setup, git-checkout refusal, prompt before copying, initial collect, and timer installation |
| `internal/cmd` | Command handlers, shared filter flag parsing, index opening (which offers setup in a terminal when there is no index), text/`--json` sanitization and framing, and source wiring; `Setup` offers to add xs's lines to the AI tools' instructions files |
| `internal/testkit` | Isolated `Env`, controllable `Clock`, synthetic `Transcripts`, full-byte `NoSecretIn`, `Terminal` with typed text |
| `internal/e2e` | End-to-end test running the built `xs` binary from an empty home with a fake `systemctl` |

## Life of a Session

```mermaid
flowchart LR
    Src["Source (claude / worker)"] --> Gate{"Forget & Leave-Out Checks"}
    Gate -- "allowed" --> ScrubRaw["Scrub (known + exact secrets)"]
    ScrubRaw --> Raw["Raw Store (plain -> .zst)"]
    Raw --> Parse["Parse via raw.Open"]
    Parse --> Rooms["Resolve Room"]
    Rooms --> ScrubIdx["Scrub (known, exact + guesses)"]
    ScrubIdx --> Idx["SQLite Index + FTS5"]
    Idx --> Search["Search / Recent / Show"]
    Search --> Print["Sanitized Text / --json + Notice"]
```

1. A command acquires the single lock in `internal/lock` before modifying raw
   files or the index (`internal/setup` acquires it only after the person says
   yes, via `collect`).
2. `internal/collect` loads secret files, the forgotten list, and the leave-out
   list; checks the PBKDF2 rules/secrets fingerprint in `collect.json`
   (rewriting copies via `raw.Rewrite` and rebuilding via `rebuild.Run` if
   changed or if no index exists); checks indexed folders for `.xs-leave-out`
   markers; then lists items from each configured `source.Source` and checks
   `internal/forget` and `internal/leaveout` before copying (noting left-out
   placement in `state/` for already-held sessions).
3. New bytes are scrubbed with `scrub.Known` and `scrub.Secrets`, then written
   privately through `internal/fsx` via `internal/raw` into `raw/` with
   progress tracked in `state/`.
4. `internal/rebuild` (`rebuild.Item` / `rebuild.Sessions`) parses from xs's
   own raw copy (plain or `.zst`) via `raw.Open`, never assuming the original
   source still exists; `internal/collect` packs quiet raw copies into verified
   `.zst` files via `raw.Pack`.
5. `internal/rooms` fills empty rooms (unless the format already names one, or
   inherits the parent room for subagents), session fields are scrubbed with
   known/exact rules plus index-only `scrub.Guess` on titles and turns, and
   `internal/index` writes the session, its turns, its working directories, and
   FTS5 entries (or a metadata-only row for placed, secret-free held left-out
   sessions so `forget --folder` can find them).
6. Queries verify the leave-out list is readable, open the index via
   `internal/index.OpenRead`, re-check `internal/leaveout` (across
   parent/subagent groups and folder matching), read `hidden` from settings so
   plain searches and `recent` cover only configured non-hidden sources (with
   removed sources treated as hidden), filter to one source with `--source` or
   to all unattended sessions with the silent `-W`/`--worker` alias, let `show`
   find every source unless `--source` is given, count matching allowed hits in
   hidden sources on search, label unattended sessions and turns `[unattended]`
   (emitting `"unattended": true` beside `"worker"` in `--json`), strip
   terminal control sequences and BiDi runes, frame transcript lines with
   `"  | "`, and always emit `core.Notice` in both text and `--json`.

## Hard Invariants

- Only `internal/index` imports `modernc.org/sqlite`.
- Only `internal/raw` imports `github.com/klauspost/compress`.
- Only `internal/fsx` creates files and directories in production code (with
  `internal/index` allowed only for the SQLite database file).
- `internal/core` imports only the Go standard library and never `os`, `net`, or
  `database/sql`.
- Enforced automatically by `TestCoreImports` and `TestOneImporter` in
  `internal/core/imports_test.go`.
