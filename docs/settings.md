# Commands and settings

This is an early version, so the names of flags and settings may still change before 1.0. The release notes will say so.

Without `-A`, a search looks only in the project you are in. That is the nearest git checkout containing your folder (worktrees share the main checkout's folder), or a folder matched by a `folder_markers` rule in the settings. If you are outside both, a search and `xs recent` cover all folders. `--folder .` keeps to the folder you are in and the folders below it.

## Commands

- `xs recent` lists recent sessions in this project, or in all folders when you are outside a project (`--limit N`, `--json`).
- `xs show ID:SEQ` shows turn `SEQ` with the turns around it (`-C N`, default 3). `ID:START-END` shows a range (`--json`).
- `xs collect` copies, scrubs, indexes and packs new or changed sessions.
- `xs rebuild` rebuilds the search index from the raw copies that `xs` keeps.
- `xs scrub` reads standard input and prints it without secrets. It needs the settings file and every secret file listed there.
- `xs check FILE` says what is wrong in a session-format file.
- `xs source list` lists the sources in use, with their kind, labels and folder.
- `xs source add [--attended] NAME DIR` adds a `session-format` source to the settings file.
- `xs where` prints where the program, settings and data folders are (`--json`).
- `xs version` prints the version of `xs` (`--json`).

These filters work on search, `recent` and `show`, unless noted. Search also takes `--limit N` and `--json`.

- `--folder NAME` filters by folder name or path. A path, such as `--folder ~/work`, covers the folders below it too.
- `-A` (or `--all`) searches or lists across all folders.
- `--engine NAME` filters by engine name, such as `claude`, `agy` or `grok`.
- `--model NAME` filters by model name, such as `example-model-1`.
- `--since WHEN` and `--until WHEN` filter by time (`30m`, `12h`, `3d`, `2w`, `2026-04-01`, local date-time, or RFC 3339).
- `--source NAME` searches, lists or shows only one source, whether it is hidden or not. Without `--folder`, it looks in all folders.
- `--kind KIND` filters by session kind: `conversation`, `job` or `subagent` (search and `recent`).
- `--role ROLE` filters by turn role: `user`, `assistant`, `tool_call`, `tool_result` or `system`. A `system` turn is text that a tool put in the user's place, not the person's own words. (Search only.)
- `--tool NAME` filters by tool name (search only).
- `--session ID` filters by session ID or the start of one (search only).

You can also search without any words, if you give at least one of `--role`, `--tool`, `--session`, `--since` or `--until`. That lists the newest matching turns.

`--json` works with search, `recent`, `show`, `where` and `version`. It doesn't work with `setup`, `collect`, `rebuild`, `leave-out`, `forget`, `scrub`, `check` or `source`.

Search and `recent` print one line under the notice that says when the last complete collect ended, and whether the newest collect did not finish. In `--json` these are `"collected"`, which is `""` if there has never been one, and `"collect_unfinished"`.

To find Chinese or Japanese words, put a `*` at the end of the word. They are only found at the start of a run of text.

## Settings

The settings are in `~/.config/xs/settings.json` (or `$XDG_CONFIG_HOME/xs/settings.json`). `xs` works without this file. Every path in it must be absolute.

```json
{
  "data_dir": "/home/pat/.local/share/xs",
  "secret_files": [],
  "pack_after_days": 7,
  "sources": [
    {"name": "claude", "kind": "claude", "path": "/home/pat/.claude/projects"},
    {"name": "agy", "kind": "agy", "path": "/home/pat/.gemini/antigravity-cli"},
    {"name": "grok", "kind": "grok", "path": "/home/pat/.grok/sessions"},
    {"name": "workers", "kind": "session-format", "path": "/home/pat/drops/workers", "unattended": true, "hidden": true}
  ],
  "folder_markers": [
    {"root": "/home/pat/work", "marker": "PROJECT.md"}
  ],
  "moved": [
    {"old": "/home/pat/kite", "new": "/home/pat/work/kite"}
  ]
}
```

### Sources

A source can be marked as `unattended` and as `hidden`. `unattended` labels its sessions as unattended, which means they ran without a person watching. `hidden` keeps its sessions out of normal searches. If you leave `unattended` out, it is `true` for a `session-format` source and `false` for every other kind. If you leave `hidden` out, it is `false`.

An older settings file that uses `worker` (or kind `worker`) still works. `"worker": true` sets both `unattended` and `hidden`, and `"worker": false` sets neither.

A `session-format` file can also say this for itself. `attended: false` adds `[unattended]`, whatever the source settings say. `attended: true` never takes that label off. All it does is make the session a `conversation` when the source's `unattended` is `false`.

Once your file has `sources` in it, only the sources listed there count. So if a later version of `xs` learns to read another tool, you have to add that tool there too.

Plain searches and `xs recent` check `hidden` in the settings every time they run, so you don't need to collect or rebuild. A source that is still in the index but no longer named in the settings counts as hidden. An unattended source that is not hidden shows up in plain searches with the label `[unattended]`.

On its last line, a plain search counts the matching hits in hidden sources (under `--json`, this is in `"hidden"`). It names the `--source NAME` flag that shows each source. If you didn't type `--folder`, the count covers all folders. If you did, it covers only that folder. Left-out sessions are never counted. `xs recent` doesn't print a count of hidden sources. `xs show ID` still finds sessions from every source, unless you give `--source`.

If you set `CLAUDE_CONFIG_DIR`, put the `projects` folder inside that folder in `sources`. A project folder that is a link is skipped.

For `agy`, `xs` goes by agy's list as it is at each collect. If agy no longer names a folder for a conversation, that folder doesn't count any more.

### Folders you have moved

Use `moved` to record folders that you have moved. Sessions made under the old path, or below it, are then found under the new folder, and they are left out when the new folder is left out. If you later create a folder under the old name again, it counts as moved too. Changes to `moved` take effect on the next `xs collect` or `xs rebuild`. `xs forget --folder` with the new folder also erases the sessions made under the old one.

### Your own secret files

To have `xs` take out the values in your own secret files, list the files like this: `"secret_files": ["/home/pat/.config/acme/tokens.env"]`. Every file named there must exist, or collecting stops.
