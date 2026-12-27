# 012: Case-Insensitive Folder Comparison via `rooms.Below`

## Decision

1. `internal/rooms.Below(path, ancestor string) (bool, error)` is the single
   place that answers whether a cleaned absolute path is `ancestor` or below it:
   - First, compare whole path parts literally; a yes is final.
   - Then, only on systems where a disk may ignore case, cut `path` to
     `ancestor`'s depth and compare the two folders through the `rooms.Disk`
     interface:
     - Both exist: `os.SameFile` on their `Lstat` results (also covering
       different Unicode normalization forms such as NFC vs NFD `é`).
     - Only one exists: no.
     - Neither exists: yes when their parents are the same folder (recursively),
       the last parts match under `strings.EqualFold`, and `pathconf` on the
       nearest existing ancestor reports case-insensitivity.
     - Disk error (such as permission denied): return an error naming both paths
       when they are equal under `strings.EqualFold`; otherwise no.
2. On Darwin (`case_darwin.go`), `Disk.IgnoresCase` calls `syscall.SYS_PATHCONF`
   with `_PC_CASE_SENSITIVE` (`11`); `0` means the volume ignores case. On all
   other operating systems (`case_other.go`), the default disk is `nil`, so the
   second step never runs and Linux behavior is unchanged.
3. Callers handle errors according to their safety posture:
   - `internal/leaveout.Judge` treats an error as left out. `Readmit` also
     removes list entries that refer to the same folder under another spelling,
     while `left-out.json` preserves the spelling that was typed.
   - `internal/forget` aborts without erasing anything and reports the error
     naming both folders.
   - `internal/search` treats an error as "not this folder". `WithRoom`
     collects every known spelling matching `Room` (or below it when
     `RoomBelow` is set) so queries and `matchesRoom` agree, and collapses
     plain-name matches that all refer to the same folder into one match.
4. Saved folder names, the index schema version, `folder_markers`, and `moved`
   are unchanged, and paths are never lower-cased.

## Known Gap

A **deleted** folder whose name contains a character written in two Unicode
forms (for example `é` as NFC U+00E9 vs NFD U+0065 U+0301) stays a gap: once the
folder is gone, `os.SameFile` cannot compare it and `strings.EqualFold` does not
normalize Unicode.

## Why

The default macOS disk treats `~/Private` and `~/private` as the same folder,
while `xs` compares stored paths byte-for-byte. Without `rooms.Below`,
`xs forget --folder ~/private` could miss sessions recorded under `~/Private`,
a folder kept out only by `left-out.json` could be collected under another
spelling, and searches could split one folder's history across spellings.
Checking literal parts first and disabling the disk check on non-Darwin systems
keeps Linux unchanged without mutating stored names or bumping the index schema.
