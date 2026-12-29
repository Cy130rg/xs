# 021: Examples-first help, `xs help COMMAND`, and compact flag errors

## Decision

1. **Examples first, flags from the flag set (`internal/cmd/help.go`, `internal/cmd/filterflags.go`):**
   - `TopHelp` and `TopFlags` frame the general help output around four runnable
     examples, the command list, and the everyday search/recent flags, pointing
     readers to `xs help COMMAND` for the rest.
   - `helpTexts` holds usage and examples for every command. Flag lines are
     generated from each command's own `flag.FlagSet` via `printDefaults`
     (`--since WHEN`, `-A, --all` on one line), using a leading backquoted
     placeholder word as the value name and omitting flags with empty usage
     text (silent aliases `-W`, `--worker`, and `--room` stay working but never
     appear in help).

2. **Safe `xs help COMMAND` dispatch (`cmd/xs/main.go`):**
   - `xs help`, `xs -h`, and `xs --help` write the general help to standard
     output with exit code 0; `xs` with no arguments writes the same text to
     standard error with exit code 2.
   - `xs help COMMAND` passes only `["--help"]` to the command handler. Extra
     arguments after a command name are refused with exit code 2
     (`help: give only the command: xs help COMMAND`) so `xs help forget ID` can
     never erase a session. The only exception is `source`, whose help covers
     `list` and `add`.
   - Every command, including the flagless commands `collect`, `scrub`, and
     `setup` (via `helpAsked`), writes its help to standard output with exit
     code 0 for `xs help COMMAND`, `xs COMMAND --help`, and `xs COMMAND -h`.

3. **Compact, sanitized flag errors (`internal/cmd/help.go`, `internal/search/filter.go`):**
   - `quietFlags` silences Go's default `flag` printer and `flagResult` formats
     a single error line with user-facing dashes (`--since`, not `-since`),
     passed through `SanitizeLine` so control characters in flag names or
     values cannot reach the terminal, followed by one example and
     `All flags: xs help COMMAND`.
   - `check` and `source` keep their search hint line after the error;
     `collect`, `scrub`, and `setup` keep their `Usage:` line.
   - Conflicting filter errors in `internal/search/filter.go` name the flags
     as typed (`--folder` and `-A`, `-W` and `--source`).

4. **Documentation (`docs/guide.md`, `docs/for-your-ai.md`):**
   - Both pages point to `xs help search` for the full flag list.

## Why

A user or AI starting from `xs --help` alone needs working examples they can
copy directly, a reliable way to inspect every flag of any command without
triggering side effects, and short error messages that show a valid line
instead of dumping the entire flag list.
