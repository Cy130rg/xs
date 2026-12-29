# 020: `xs source list` and `xs source add`

## Decision

1. **Byte-preserving settings edit (`internal/config/edit.go` and `LoadBytes`):**
   - `config.LoadFile` delegates decoding and validation of file bytes to
     `config.LoadBytes`, so an edit can be verified in memory against the exact
     same rules before touching disk.
   - `config.AddSourceJSON` scans raw JSON byte offsets directly (avoiding
     `Decoder.InputOffset` positioning quirks after `More()`), matches top-level
     keys case-insensitively (`strings.EqualFold`) to mirror `encoding/json`,
     and encodes strings with `SetEscapeHTML(false)` so paths containing `&`
     stay readable.
   - Existing formatting, key order, spacing, and legacy keys (`rooms`,
     `worker`) are left untouched byte for byte. Before returning bytes to
     write, `AddSourceJSON` re-loads the result with `LoadBytes` and requires
     exact equality with the old configuration plus the new source; otherwise it
     fails and tells the user to edit `settings.json` by hand.

2. **Preserving built-in sources and flagging the fixed list:**
   - When `settings.json` is missing, omits `sources`, or sets `sources` to
     `null`, the active built-in sources (`claude`, `agy`, `grok`) are written
     out alongside the new source so adding one tool never drops the built-in
     ones. In that case `xs source add` also prints the notice that only listed
     sources count from then on.
   - When `sources` is already an array (including `[]`), only the new entry is
     appended and the notice is not printed.

3. **Trust label and refusals (`internal/cmd/sourcecmd.go`):**
   - New sources use kind `session-format`. Without `--attended`, neither
     `unattended` nor `hidden` is written (so missing `unattended` defaults to
     `true` and sessions show `[unattended]`), and a second line explains what
     to change if the person types in that tool. `--attended` writes
     `"unattended": false` and is accepted anywhere among the arguments via
     `parseArgs`.
   - `xs source add` refuses invalid or taken names (including built-in names
     even when `sources` is `[]`), missing or non-directory paths, paths that
     equal, contain, or lie inside another source or the `xs` data folder
     (following symbolic links and using `rooms.Below` for case-aware
     comparison), and settings that fail to load. On any refusal the settings
     file is left untouched.

4. **Symbolic-link-safe writes:**
   - `resolveSettingsFile` inspects `settings.json` with `os.Lstat` and follows
     symbolic links so `fsx.WriteAtomic` updates the target file instead of
     replacing the link itself. Dangling links fail instead of being treated as
     missing files.
   - `fsx.MkdirPrivate` is called only when creating a missing parent folder,
     leaving existing directory permissions untouched.

5. **Command interface (`cmd/xs/main.go`, `internal/cmd/sourcecmd.go`):**
   - `xs source list` shows each active source's name, `kind=` (displaying
     legacy `worker` as `session-format`), `[unattended]`, `[hidden]`,
     `[no such folder]`, and path. All printed lines are sanitized via
     `core.SanitizeLine` / `core.SanitizeText`.
   - Because `source` is a common search word, wrong arguments print usage plus
     `To search for the word "source": xs search source ...` and exit 2.

## Why

Converter authors should be able to register a drop folder without hand-editing
`settings.json`, where a typo or an incomplete `sources` array silently breaks
collection or hides built-in tools.
