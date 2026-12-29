# 019: `xs check FILE` Uses Shared Validation Without Echoing File Content

## Decision

1. **Shared validation rules (`internal/source/worker/check.go` and `worker.go`):**
   - `inspectHeaderLine` and `inspectBodyLine` hold the single set of rules for
     session-format header and body records.
   - `Source.Parse` (and `Source.Cwds` via `parseHeader`) and `Check`/`CheckFile`
     both call those two functions, so what `xs check` reports cannot drift
     from what `xs` leaves out or skips.
   - `inspectHeaderLine` reports every problem on line 1 rather than stopping at
     the first. When `json.Unmarshal` fails on a type mismatch, it decodes
     top-level fields individually so subsequent fields are still checked
     accurately.

2. **Nothing from the file is printed:**
   - `Finding.Reason` and `Finding.Effect` use only fixed strings and our own
     JSON field names (`sessionHeader` / `turnRecord`).
   - Raw `encoding/json` error messages, `UnmarshalTypeError.Value`, unknown
     keys, field values, and version numbers are never included in findings or
     reader header errors.
   - File paths in errors from `CheckFile` and flag errors in `cmd.Check` are
     passed through `core.SanitizeLine` / `core.SanitizeText`, and printed
     findings pass through `core.SanitizeLine`.

3. **Safe reading and trailing line breaks:**
   - `CheckFile` opens only ordinary regular files with `fsx.OpenRegular`,
     refusing symbolic links, folders, and special files without blocking, and
     enforces `MaxFileSize` (64 MiB).
   - A trailing non-blank line without a line break is reported as waiting for
     `xs collect` and is not counted as a turn (and after line 1 that is the
     only finding for that line). `Source.Parse` itself is unchanged.

4. **Command interface (`internal/cmd/check.go`, `cmd/xs/main.go`):**
   - `xs check FILE` needs no settings, opens no index, takes no lock, writes
     nothing, has no `--json` flag, and prints no notice.
   - Output is capped at 20 findings, followed by `and N more.` when more exist.
   - Exit codes: `0` when nothing is wrong, `1` for findings or a file that
     cannot be opened, `2` for wrong arguments or unknown flags.
   - Because `check` is also a common search word, wrong arguments or an
     unopenable file print `To search for the word "check": xs search check ...`
     as a second line on stderr.

## Why

Converter authors need concrete line-by-line feedback when `xs` rejects a file
or skips lines, without risking terminal escape injection or leaking untrusted
transcript values through parser errors. Sharing `inspectHeaderLine` and
`inspectBodyLine` keeps the checker and reader in lockstep over time.
