# 016: Search All Folders Outside a Project

## Decision

1. **`rooms.Find` beside `rooms.Resolve` (`internal/rooms/rooms.go`):**
   - `Find(cwd, rules) (string, bool, error)` performs the walk upward looking
     for a `.git` entry or a matching `folder_markers` rule and reports whether
     one was found.
   - `Resolve` calls `Find` and keeps its existing signature and behavior so
     index-time folder naming (`internal/rebuild`) stays unchanged.

2. **Default to all folders outside a project (`internal/search/filter.go`):**
   - When `Filter.WithRoom` handles an empty `Room` (no `--folder` typed), it
     calls `rooms.Find`. If a project was found, filtering behaves as before.
     If not, it sets `AllRooms = true` so search and `recent` cover all folders
     just as with `-A`, with no "in other folders" count or hint.
   - `--folder .` still takes the typed-path branch and stays scoped to the
     current folder and the folders below it, inside a project or not.
   - Left-out filtering runs unchanged through the same judge as `-A`, whether
     the search starts from the home folder or from a left-out folder itself.

3. **Tilde expansion for `--folder` and `--room` (`internal/cmd/filterflags.go`):**
   - `BindFilterFlags` expands `~` and `~/` to the user's home directory for
     both `--folder` and `--room` before comparing the two values, so quoted or
     `--folder=~/...` forms work as paths and match their expanded full path.
   - `~name` forms are left unchanged.

## Why

Running `xs` from the home folder or another plain directory rarely means
"only sessions whose working directory was exactly this folder." Defaulting to
all folders outside a git repository or marked folder removes dead-end "nothing
here, add -A" results while keeping project-scoped searches inside projects
unchanged and keeping `--folder .` available when someone wants one plain folder
subtree.

Separating `Find` from `Resolve` ensures existing and newly indexed sessions
continue to receive the exact same folder names. Expanding `~` where flags are
parsed handles `--folder=~/path` and `--folder '~/path'`, where the shell does
not perform tilde expansion.
