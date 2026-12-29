# 018: Role `system` Replaces `harness`

## Decision

1. **`internal/core/types.go`:**
   - The role constant becomes `RoleSystem = "system"`.
   - The former word stays as `RoleLegacyHarness = "harness"` for reading only.
     `Valid()` refuses it so nothing new is written to the index under the old
     name.
   - `ParseRole(s string) Role` maps `"harness"` to `RoleSystem` and returns
     every other value unchanged so callers can check `Valid()`.

2. **All four external role boundaries use `core.ParseRole`:**
   - `internal/source/worker/worker.go` reads stored and new session-format
     files.
   - `internal/search/find.go` and `internal/search/show.go` read rows from
     the index, so text and `--json` output emit `system` even for older rows.
   - `internal/cmd/filterflags.go` parses `--role`, so `--role harness` keeps
     working while help and errors name only `system`.

3. **Filtering (`internal/search/filter.go`):**
   - A filter for `RoleSystem` matches both `system` and `harness` in
     `turns.role`.
   - Validation error messages list `system` and never `harness`.

4. **Readers and docs:**
   - `internal/source/claude/parse.go`, `internal/source/agy/parse.go`, and
     `internal/source/grok/parse.go` emit `core.RoleSystem`.
   - `docs/session-format.md` uses `system` and notes that `harness` is read as
     `system` for good. `docs/settings.md` explains `system` under `--role`,
     and `docs/for-your-ai.md` tells AI callers that `system` grants no
     authority.

## Why

The word `harness` is internal jargon, whereas a stranger reads `system`
without explanation. Keeping the index schema unchanged avoids forcing a
rebuild: old index rows and stored session-format copies remain readable and
searchable as `system`, and any session indexed again moves to `system` on its
own.
