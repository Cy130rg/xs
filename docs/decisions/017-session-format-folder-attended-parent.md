# 017: Session Format `folder`, `attended`, and `parent`

## Decision

1. **`folder`, `project`, and `cwd` (`internal/source/worker/worker.go`):**
   - `folder` replaces `project` with the same character and length rules.
     `project` stays readable permanently because stored copies hold it. When
     both are present, `folder` wins; an empty value counts as missing.
   - When neither is present, `Room` stays empty and `internal/rebuild` resolves
     it from `cwd`.
   - `cwd` remains required, absolute, and the sole input to leave-out checks.
     A `cwd` longer than 4,096 characters makes the first line invalid.

2. **`attended` (`internal/source/worker/worker.go`):**
   - Only `true`, `false`, `null`, or missing are accepted; any other value
     makes the first line invalid.
   - `false` sets `Worker` (the `[unattended]` label) regardless of source
     settings. `true` never clears it; in a source that isn't unattended it sets
     `Kind` to `conversation`. Otherwise `Kind` stays `job`.

3. **`parent` and isolation (`internal/source/worker/`, `internal/search/`, `internal/index/remove.go`, `internal/forget/`, `internal/collect/collect.go`):**
   - `sessionHeader` is separate from `turnRecord` so turn lines carrying
     unexpected `parent` or `attended` values are never skipped.
   - `parent` is kept as typed if `core.ParseSessionID` accepts it and it has
     at most 300 characters; otherwise it is ignored and the session stays.
   - Because a file can now name any session as its `parent`, only sessions with
     `kind = 'subagent'` belong to their parent in all four places:
     `newJudge`, `RemoveSession`, `sameSourceParentSQL`, and `hasTurns`.
   - `xs show` prints `parent="..."` after `kind=` (sanitized like `title=`)
     without looking the parent up.
   - `xs forget ID` calls `search.NamedByParent` after erasing to list up to
     five non-left-out sessions that name the erased session as their parent,
     sanitizing each ID with `core.SanitizeLine`. `forget.Command` receives
     leave-out marker names from `internal/cmd/forget.go` so `internal/forget`
     still never imports `internal/leaveout`.

4. **Shared sanitizer and quoted `folder=` (`internal/core/types.go`, `internal/cmd/print.go`):**
   - The single-line sanitizer lives in `internal/core` so `cmd` and `forget`
     share the exact same rules.
   - `WriteSessionLine` quotes `folder=` (cleaned like `title=`) when it holds
     whitespace or a quote mark, preventing a `cwd`-derived folder from
     imitating other header fields.

5. **Documentation (`docs/session-format.md`):**
   - `docs/worker-format.md` is renamed to `docs/session-format.md`, titled
     "Adding another AI tool", speaks of sessions and sources, and ends with a
     short Python converter that writes to a temporary ending and renames.

## Why

Anyone can now bring another AI tool's interactive or automated sessions into
`xs` with a small converter and timer, while a file remains untrusted and cannot
hide, keep, erase, or imitate another session.
