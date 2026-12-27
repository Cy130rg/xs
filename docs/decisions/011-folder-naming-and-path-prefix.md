# 011: User-Facing "folder" Naming and Typed-Path Subfolder Matching

## Decision

1. Every user-facing option, output label, JSON field, error message, settings
   key, and documentation page says **folder** instead of **room**:
   - The filter flag is `--folder NAME` (with `--room` still accepted silently
     as an alias; passing both with different values exits 2). Help output omits
     flags whose usage string is empty so `--room` never appears in `-h`.
   - Session lines print `folder=...` and JSON output uses `"folder"`.
   - The settings key is `folder_markers` (with the legacy key `rooms` still
     read silently; setting both keys in one file is an error naming both).
     Marshaling a loaded `Config` preserves whichever key (`rooms` or
     `folder_markers`) was present in the file, and writes `folder_markers` for
     new files.
2. Internal Go identifiers (`internal/rooms`, `Filter.Room`, `Config.Rooms`,
   `RoomRule`), SQLite column names (`sessions.room`), and the index schema
   version stay unchanged.
3. When `--folder` is given a typed path (`.` or `..`, or starting with `/`,
   `./`, or `../`, or ending with `/`), search and `recent` match that resolved folder and every
   folder below it, using exact character-prefix comparison with a trailing `/`
   (`/` matches everything) instead of `LIKE`, and `elsewhere` excludes those
   subfolders. A plain name (`my-app`, `team/my-app`) continues to match a
   single folder.

## Why

"Room" was the word of an early version; people expect "folder". Changing the
user-facing names once, before the first release, avoids carrying the old word
forward while preserving compatibility with existing scripts, settings files, and
indexes without a schema bump or unnecessary internal churn.

Matching subfolders for typed paths makes `xs --folder DIR` consistent with
`xs forget --folder DIR`, so someone inspecting what a folder holds before
erasing it sees the same sessions that `forget` will remove. Exact prefix
comparison avoids SQL `LIKE` wildcard bugs for `_` and `%` in folder names and
prevents `/home/pat/work` from matching `/home/pat/workshop`.
