# Settings

This is an early version: names of flags and settings may still change before 1.0. The release notes will say so.

Without `-A`, a search looks only in the folder you are in. That folder is the nearest git checkout containing your folder (worktrees share the main checkout's folder), a folder matched by a `folder_markers` rule in settings, or the folder itself.

## Every day

- `xs recent` — list recent sessions in this folder (`--limit N`, `--json`).
- `xs show ID:SEQ` — show turn `SEQ` with context (`-C N`, default 3), or `ID:START-END` for a range (`--json`).
- `xs collect` — copy, scrub, index, and pack new or changed sessions.
- `xs rebuild` — rebuild the search index from `xs`'s raw copies.
- `xs scrub` — read standard input and print it without secrets (requires the settings file and every listed secret file).
- `xs where` — print the program, settings, and data folders (`--json`).
- `xs version` — print the `xs` version (`--json`).

Filters work on search, `recent`, and `show` unless noted (search also takes `--limit N` and `--json`):

- `--folder NAME` — filter by folder name or path. A path, such as `--folder ~/work`, covers the folders below it too.
- `-A` (or `--all`) — search or list across all folders.
- `--engine NAME` — filter by engine name, such as `claude`, `agy`, or `grok`.
- `--model NAME` — filter by model name, such as `example-model-1`.
- `--since WHEN` / `--until WHEN` — filter by time (`30m`, `12h`, `3d`, `2w`, `2026-04-01`, local date-time, or RFC 3339).
- `-W` (or `--worker`) — show only worker sessions.
- `--kind KIND` — filter by session kind: `conversation`, `job`, or `subagent` (search and `recent`).
- `--role ROLE` — filter by turn role: `user`, `assistant`, `tool_call`, `tool_result`, or `harness` (search only).
- `--tool NAME` — filter by tool name (search only).
- `--session ID` — filter by session ID or prefix (search only).

Search also runs without words when given at least one of `--role`, `--tool`, `--session`, `--since`, or `--until`, listing the newest matching turns.

`--json` is supported on search, `recent`, `show`, `where`, and `version` (not on `setup`, `collect`, `rebuild`, `leave-out`, `forget`, or `scrub`).

Search and `recent` print one line under the notice showing when the last complete collect ended, and whether the newest one did not finish (in `--json`: `"collected"`, `""` when never, and `"collect_unfinished"`).

Chinese and Japanese words are found with a `*` at the end, and only at the start of a run of text.

## Settings

Settings live at `~/.config/xs/settings.json` (or `$XDG_CONFIG_HOME/xs/settings.json`). `xs` works without this file. Every path in it must be absolute.

```json
{
  "data_dir": "/home/pat/.local/share/xs",
  "secret_files": [],
  "pack_after_days": 7,
  "sources": [
    {"name": "claude", "kind": "claude", "path": "/home/pat/.claude/projects", "worker": false},
    {"name": "agy", "kind": "agy", "path": "/home/pat/.gemini/antigravity-cli", "worker": false},
    {"name": "grok", "kind": "grok", "path": "/home/pat/.grok/sessions", "worker": false},
    {"name": "workers", "kind": "worker", "path": "/home/pat/drops/workers", "worker": true}
  ],
  "folder_markers": [
    {"root": "/home/pat/work", "marker": "PROJECT.md"}
  ],
  "moved": [
    {"old": "/home/pat/kite", "new": "/home/pat/work/kite"}
  ]
}
```

If you set `CLAUDE_CONFIG_DIR`, put that folder's `projects` folder in `sources`. A project folder that is a link is skipped.

For `agy`, `xs` goes by agy's list as it stands at each collect; a folder that agy no longer names for a conversation doesn't count any more.

`moved` records folders that have moved so sessions made under the old path (or below it) are found under the new folder and left out when the new folder is. A folder created again later under the old name counts as moved too. Changes to `moved` take effect on the next `xs collect` or `xs rebuild`. `xs forget --folder` with the new folder also erases the sessions made under the old one.

To scrub values from your own secret files, list them like `"secret_files": ["/home/pat/.config/acme/tokens.env"]`; every file named there must exist, or collecting stops.
