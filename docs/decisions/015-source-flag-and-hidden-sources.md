# 015: `--source NAME` and Hidden Sources

## Decision

1. **Settings-time visibility (`internal/search/filter.go`):**
   - Plain searches and `recent` read `hidden` from `settings.json` on every
     run via `Filter.WithSources(cfg.Sources)`. Nothing about `hidden` is
     stored in the index, and no schema or collector change is made.
   - Any source present in the index but absent from `settings.json` counts as
     hidden, so removing a source from settings never exposes its sessions in
     plain searches.
   - `Find`, `Recent`, and `WithRoom` (when it has a folder to look up) return
     an error when a `Filter` was never given configured sources. `Show`
     without `--source` or `-W` still searches every source.

2. **`--source NAME` and silent `-W`/`--worker`:**
   - `--source NAME` restricts search, `recent`, and `show` to that single
     source, hidden or not. Without `--folder`, it searches all folders like
     `-W`. An empty value is a usage error.
   - `-W` and `--worker` keep working as before (every unattended session,
     hidden or not), but are omitted from help output like `--room`. Combining
     `-W` with `--source` is a usage error.
   - `xs show ID` still finds sessions of every source; with `--source`, only
     that source. `xs show` sets `AllSources` when neither `--source` nor `-W`
     is given so `show --folder NAME ID` resolves folder names across all
     sources.
   - When `--source` finds nothing and the settings do not name that source,
     search and `recent` append `; the settings name no source "NAME"` (with
     `(they name ...)` when settings list any sources).

3. **Hidden-source counts (`internal/search/find.go`):**
   - Plain searches (no `--source`, no `-W`) run a second read query counting
     matching hits in hidden sources grouped by `s.source`, sorted by source
     name. `recent` does not run this count.
   - Every row in the hidden count goes through the same `leaveout.Judge` check
     as hits, so left-out sessions are never counted or hinted at.
   - Without a typed `--folder`, the count covers all folders (`roomFromCwd`
     clears the cwd folder filter when building the hidden query); with a typed
     `--folder`, it covers only that folder or path subtree.
   - `WithRoom` compares path lookups and `matchingRooms` against folders from
     all sources so a folder held only by a hidden source is still counted for
     `--folder /path`. Bare-name matching and "did you mean" suggestions still
     query only the sources being searched.
   - `FindResult.Hidden` is always non-nil so `--json` emits `"hidden": []`
     when nothing matches in hidden sources.

4. **Unattended label and JSON field (`internal/cmd/print.go`, `internal/core/types.go`):**
   - The printed label `[UNTRUSTED WORKER]` becomes `[unattended]` on sessions
     and turns. Titles remain quoted via `strconv.Quote`.
   - `Session.MarshalJSON` and `SessionSummary.MarshalJSON` emit
     `"unattended": true` beside `"worker": true` while keeping `worker` and
     `untrusted` unchanged. Go field names stay unchanged.

## Why

Checking `hidden` in settings at query time avoids index migrations and lets
users change visibility immediately without re-collecting or rebuilding. Treating
unconfigured sources as hidden fails closed. Running a second query through the
same leave-out judge keeps counts accurate without storing derived state or
leaking left-out folders.
