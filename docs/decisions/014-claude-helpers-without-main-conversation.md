# 014: Claude Helpers Whose Main Conversation Is Gone

## Decision

1. **Three-valued `source.Placement` (`internal/source/source.go`):**
   - `source.Source.Cwds` returns `([]string, source.Placement, error)` instead
     of `([]string, bool, error)`.
   - `Unplaced` is the zero value (`iota`) so an unset value fails closed.
     `Placed` means every session file was read and placed. `MainGone` means
     every remaining file was read and placed, but the main conversation file
     (`NATIVE.jsonl` or `NATIVE.jsonl.prev-N`) is gone.
   - Only `internal/source/claude` emits `MainGone`; `agy`, `grok`, `worker`,
     and `fake` return only `Unplaced` or `Placed`. `source.WithMoved` passes
     `Placement` through unchanged.
   - An unreadable file, a close error, a conversation record without a `cwd`,
     or no folders at all still returns `Unplaced`, even when the main file is
     gone.
2. **Empty-list rule in `leaveout.Judge`:**
   - `MainGone` sessions are judged by their helpers' folders only while the
     left-out list (`left-out.json`) is empty. As soon as any folder is on the
     list, `leaveout.Judge` leaves all `MainGone` sessions out.
   - Any unknown or invalid `Placement` value fails closed as left out.
   - Markers discovered during a collect are already added to `left-out.json`
     (`collect.keepOut` and `rebuild.Item`).
3. **Re-judge at query time (`internal/search/sessions.go`):**
   - No new index column is added. `newJudge` tracks `hasMain` per group (true
     when a row with `parent == ""` exists in `sessions`). Groups with
     `unplaced != 0` stay `Unplaced`; groups with `!hasMain` are judged as
     `MainGone`; all others are `Placed`.
   - The per-query cache key includes `Placement` so `Placed` and `MainGone`
     groups sharing the same folders never reuse each other's result.
4. **No placeholder row and recoverable note:**
   - In `rebuild.Item`, a left-out `MainGone` session gets no placeholder row
     (like `Unplaced`), and `Item` returns `ItemOutcome` (`ItemIndexed`,
     `ItemLeftOut`, `ItemMainGoneLeftOut`).
   - In `collect.copyOne`, the left-out note written to `state/` sets
     `Unplaced: true` only for `source.Unplaced` (or when a folder name holds a
     secret), not for `source.MainGone`, so the session comes back when the
     left-out list is empty again.
   - `collect.rewrite` passes the three-valued `Placement` to `leaveout.Judge`.
5. **Deduplicated count in `xs collect`:**
   - `collect.Report.MainGoneLeftOut` counts each session left out only because
     its main conversation is gone (verified by checking `leaveout.Judge` with
     `source.Placed` is false) once per collect across both `copyOne` and
     `finish`.
   - `finish` rechecks sessions without a main row whenever `left-out.json` is
     non-empty, and `hasTurns` checks both the session and its subagents so
     healthy helper-only sessions are not re-indexed every run. If a marker is
     first met while the index is being written (in `rebuild.Run` or `finish`),
     after a helper-only session was already written, the marker's folder is on
     the leave-out list from then on and `xs` judges again at every query
     (`newJudge`: find, show, recent, rooms), so the session is not found from
     that moment. The next `xs collect` sees a non-empty list and no main row,
     takes the session out of the index, and counts it (so for one run the
     count can be too low by these sessions, which is accepted).
   - `cmd.Collect` prints one line with the count and reason when
     `MainGoneLeftOut > 0` (no line at zero, no names or paths, unchanged exit
     code).

## Why

A missing `SESSION.jsonl` hides the folder where the main conversation ran, so
when any folder is left out `xs` cannot tell whether the helpers belong to it.
While the left-out list is empty there is no excluded folder to protect, so
keeping those helpers recovers transcripts that would otherwise be silently
dropped. Guessing the folder from the project directory name was rejected
because it can expose sessions that must stay out.
