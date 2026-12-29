# Adding another AI tool

Write a converter that turns your tool's transcripts into the line-delimited
JSON format below, run it on a timer, and register its output folder with
`xs source add NAME DIR` (see [settings](settings.md)). `xs` reads the files
and never runs anyone's code.

Everything in a source folder is untrusted: `xs` validates every path, enforces
size limits, ignores links and archives, and takes trust and source identity
strictly from its own settings.

## Files and Session ID

- Each transcript is a UTF-8 file ending in `.jsonl`, anywhere below the
  configured source folder.
- Only ordinary regular files are read. Symbolic links at any level, named
  pipes, sockets, devices, directories, and files with any other ending
  (including `.zst`) are ignored and never followed.
- Each file is at most 64 MiB (`67,108,864` bytes). A `.jsonl` file over this
  limit is refused and reported with an error.
- **There is no `id` field in this format.** A session's native ID is derived
  solely from its path below the source folder without the trailing `.jsonl`,
  with each `/` replaced by `~`, and prefixed by the source name from `xs`
  settings (`source:native`).
- Every path component may contain only ASCII `A-Z`, `a-z`, `0-9`, `.`, `_`,
  and `-`. No component may start with `.`. The relative path without `.jsonl`
  is at most 200 characters in total.
- Because `~` is disallowed in file and directory names, two different files
  cannot map to the same session ID, and no file can replace another session.

## Line-Delimited JSON Records

Each line is one JSON object, written as the event happens. The converter
appends new lines and never modifies earlier lines, so a crashed or active run
still leaves a readable prefix.

All `TIME` fields use RFC 3339 format (for example `2026-04-01T10:00:00Z`).

### First Line: `session`

```json
{"type":"session","version":1,"engine":"...","folder":"...","cwd":"/...","title":"...","job":"...","model":"...","started":"TIME","attended":true,"parent":"..."}
```

- Required fields: `type` (must be `"session"`), `version` (must be `1`),
  `engine`, and `cwd`.
- `cwd` must be an absolute path of at most 4,096 characters. It alone decides
  leaving out: a missing, relative, or over-length `cwd`, or a missing or
  invalid first line in the `.jsonl` file or any kept `.jsonl.prev-N` copy,
  marks the session as unplaced and leaves it out.
- `folder` (optional) names where the session belongs, truncated to 200
  characters. The older name `project` stays readable with the same rules; when
  both are present, `folder` counts. An empty value counts as missing. Without
  either, the session's folder comes from `cwd`.
- `engine` and `folder` (or `project`) may contain only ASCII `A-Z`, `a-z`,
  `0-9`, `.`, `_`, `/`, and `-`. Any other character makes the first line
  invalid.
- `attended` (optional) is `true`, `false`, or `null`. `false` adds the label
  `[unattended]`, whatever the source settings say. `true` never takes
  `[unattended]` off; in a source that isn't unattended it makes the session a
  `conversation`. Otherwise the session stays a `job`. Any other value makes
  the first line invalid.
- `parent` (optional) is the full ID of the session that started this one, such
  as `claude:0b7e2c14`. It is kept as typed if it is a valid session ID of at
  most 300 characters; otherwise it is ignored and the session stays. `xs show`
  prints it without looking up whether that session exists or is left out, and
  it never ties sessions together for leaving out or erasing.
- `job` names what started the run. `title` is used as the session title when
  present; otherwise `xs` falls back to `job`.
- `model` sets the default model for turns that omit their own `model`.
- `started` records when the run began (`TIME`).
- Any `worker`, `id`, `source`, or `kind` field in the record is ignored.

### Turn Lines: `turn`

```json
{"type":"turn","time":"TIME","role":"user|assistant|tool_call|tool_result|system","text":"...","tool":"...","model":"...","is_error":false}
```

- `Seq` is the 0-based line number in the file.
- Allowed roles: `user`, `assistant`, `tool_call`, `tool_result`, `system`. The older name `harness` is read as `system` for good.
- `model` falls back to the first line's `model` when omitted.
- `tool_call` text is truncated at 4,000 characters and `tool_result` text is
  truncated at 2,000 characters.
- `is_error` marks a failed tool result.
- Unknown record types, unknown roles, extra `session` lines, and broken JSON
  lines are skipped and counted in `Skipped`. A trailing line without a line
  break isn't copied by `xs collect` until its line break is there.

### Last Line: `end`

```json
{"type":"end","time":"TIME"}
```

- Marks the session as finished (`Finished` is `true`).
- Without an `end` record, the run is still going or broke off and `Finished`
  is `false`.

## Trust and Secrets

- Whether a source is unattended (`unattended: true`) and which source prefix
  its ID carries come exclusively from `xs` settings, never from file contents
  (a file can only add `[unattended]` with `"attended": false`, never remove
  it).
- The converter should remove secrets before writing each line; `xs` scrubs
  again before saving its raw copy and index.

## Example

```jsonl
{"type":"session","version":1,"engine":"example-engine","folder":"acme/widgets","cwd":"/workspace/widgets","title":"Fix widget parser","job":"job-42","model":"example-model-1","started":"2026-04-01T10:00:00Z"}
{"type":"turn","time":"2026-04-01T10:00:01Z","role":"user","text":"Fix the parser crash on empty input."}
{"type":"turn","time":"2026-04-01T10:00:02Z","role":"system","text":"Check workspace files first."}
{"type":"turn","time":"2026-04-01T10:00:03Z","role":"assistant","model":"example-model-2","text":"I will run the unit tests."}
{"type":"turn","time":"2026-04-01T10:00:04Z","role":"tool_call","tool":"shell","text":"go test ./..."}
{"type":"turn","time":"2026-04-01T10:00:05Z","role":"tool_result","tool":"shell","text":"ok acme/widgets","is_error":false}
{"type":"turn","time":"2026-04-01T10:00:06Z","role":"assistant","text":"Parser fix verified and tests pass."}
{"type":"end","time":"2026-04-01T10:00:07Z"}
```

## Example converter

Write under another ending and rename, so that `xs` never reads half a file.
Run `xs check FILE` on the converter's output to see line by line what `xs`
would leave out, skip, or ignore. It needs no settings, opens no index, and
exits 0 when nothing is wrong.

```python
# convert.py IN OUT: each IN/NAME.json becomes OUT/NAME.jsonl
import json, os, sys
from pathlib import Path

src, out = Path(sys.argv[1]), Path(sys.argv[2])
out.mkdir(parents=True, exist_ok=True)
for path in sorted(src.glob("*.json")):
    chat = json.loads(path.read_text(encoding="utf-8"))
    lines = [{"type": "session", "version": 1, "engine": "example-tool", "cwd": chat["folder"],
              "title": chat["name"], "started": chat["began"], "attended": True}]
    for m in chat["messages"]:
        role = {"me": "user", "ai": "assistant"}.get(m["from"], "system")
        lines.append({"type": "turn", "time": m["at"], "role": role, "text": m["text"]})
    new = out / (path.stem + ".tmp")
    new.write_text("".join(json.dumps(x) + "\n" for x in lines), encoding="utf-8")
    os.replace(new, out / (path.stem + ".jsonl"))
```
