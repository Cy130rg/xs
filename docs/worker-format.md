# Worker Drop-Folder Format

With this format you can add another AI tool: write its sessions into a folder
as below, and add that folder to `sources` in the [settings](settings.md). These
sessions stay out of normal searches; `-W` searches them. `xs` reads the files
and never runs anyone's code.

A worker running inside a container writes its transcript to a drop folder on
the host, and `xs` collects it later. Everything in the drop folder is
untrusted: `xs` validates every path, enforces size limits, ignores links and
archives, and takes trust and source identity strictly from its own settings.

## Files and Session ID

- Each transcript is a UTF-8 file ending in `.jsonl`, anywhere below the
  configured drop folder.
- Only ordinary regular files are read. Symbolic links at any level, named
  pipes, sockets, devices, directories, and files with any other ending
  (including `.zst`) are ignored and never followed.
- Each file is at most 64 MiB (`67,108,864` bytes). A `.jsonl` file over this
  limit is refused and reported with an error.
- **There is no `id` field in this format.** A session's native ID is derived
  solely from its path below the drop folder without the trailing `.jsonl`,
  with each `/` replaced by `~`, and prefixed by the source name from `xs`
  settings (`source:native`).
- Every path component may contain only ASCII `A-Z`, `a-z`, `0-9`, `.`, `_`,
  and `-`. No component may start with `.`. The relative path without `.jsonl`
  is at most 200 characters in total.
- Because `~` is disallowed in file and directory names, two different files
  cannot map to the same session ID, and no file can replace another session.

## Line-Delimited JSON Records

Each line is one JSON object, written as the event happens. The producer
appends new lines and never modifies earlier lines, so a crashed or active run
still leaves a readable prefix.

All `TIME` fields use RFC 3339 format (for example `2026-04-01T10:00:00Z`).

### First Line: `session`

```json
{"type":"session","version":1,"engine":"...","project":"...","cwd":"/...","title":"...","job":"...","model":"...","started":"TIME"}
```

- Required fields: `type` (must be `"session"`), `version` (must be `1`),
  `engine`, `project`, and `cwd`.
- `cwd` must be an absolute path: the project's folder on the host when it has
  one (so leaving out that folder also leaves out its workers' sessions),
  otherwise the folder inside the container. A missing or relative `cwd`, or a
  missing/invalid first line in the `.jsonl` file or any kept `.jsonl.prev-N`
  copy, marks the session as unplaced and leaves it out.
- `engine` and `project` may contain only ASCII `A-Z`, `a-z`, `0-9`, `.`, `_`,
  `/`, and `-`. Any other character makes the first line invalid because `xs`
  prints both without quotes.
- `project` becomes the session's folder, truncated to 200 characters.
- `job` names what started the run. `title` is used as the session title when
  present; otherwise `xs` falls back to `job`.
- `model` sets the default model for turns that omit their own `model`.
- `started` records when the run began (`TIME`).
- Any `worker`, `id`, or `source` field in the record is ignored.

### Turn Lines: `turn`

```json
{"type":"turn","time":"TIME","role":"user|assistant|tool_call|tool_result|harness","text":"...","tool":"...","model":"...","is_error":false}
```

- `Seq` is the 0-based line number in the file.
- Allowed roles: `user`, `assistant`, `tool_call`, `tool_result`, `harness`.
- `model` falls back to the first line's `model` when omitted.
- `tool_call` text is truncated at 4,000 characters and `tool_result` text is
  truncated at 2,000 characters.
- `is_error` marks a failed tool result.
- Unknown record types, unknown roles, extra `session` lines, and broken JSON
  lines (including a trailing partial line) are skipped and counted in
  `Skipped`.

### Last Line: `end`

```json
{"type":"end","time":"TIME"}
```

- Marks the session as finished (`Finished` is `true`).
- Without an `end` record, the run is still going or broke off and `Finished`
  is `false`.

## Trust and Secrets

- Whether a session is marked as a worker (`worker: true`) and which source
  prefix its ID carries come exclusively from `xs` settings, never from file
  contents.
- The producer should remove secrets before writing each line; `xs` scrubs
  again before saving its raw copy and index.

## Example

```jsonl
{"type":"session","version":1,"engine":"example-engine","project":"acme/widgets","cwd":"/workspace/widgets","title":"Fix widget parser","job":"job-42","model":"example-model-1","started":"2026-04-01T10:00:00Z"}
{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":"Fix the parser crash on empty input."}
{"type":"turn","time":"2026-04-01T10:00:02Z","role":"harness","text":"Check workspace files first."}
{"type":"turn","time":"2026-04-01T10:00:03Z","role":"assistant","model":"example-model-2","text":"I will run the unit tests."}
{"type":"turn","time":"2026-04-01T10:00:04Z","role":"tool_call","tool":"shell","text":"go test ./..."}
{"type":"turn","time":"2026-04-01T10:00:05Z","role":"tool_result","tool":"shell","text":"ok acme/widgets","is_error":false}
{"type":"turn","time":"2026-04-01T10:00:06Z","role":"assistant","text":"Parser fix verified and tests pass."}
{"type":"end","time":"2026-04-01T10:00:07Z"}
```
