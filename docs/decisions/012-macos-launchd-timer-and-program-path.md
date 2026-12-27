# 012: macOS Launchd Timer and Shared Program-Path Resolution

## Decision

1. **Launchd user agent (`internal/timer/launchd.go`, no build tag):**
   - On macOS (`internal/timer/darwin.go`), `timer.System()` returns `*Launchd`.
     Keeping `launchd.go` free of a build tag lets its tests run on Linux with a
     stand-in `launchctl`. `other.go` now covers `!linux && !darwin`.
   - The job file is `~/Library/LaunchAgents/xs-collect.plist` (mode `0600`,
     written via `fsx.WriteAtomic`), with `Label` `xs-collect`,
     `ProgramArguments` `[program, "collect"]`, `StartCalendarInterval` at
     minutes `0`, `15`, `30`, and `45` (so runs missed during sleep are made up
     for, unlike `StartInterval`), no `RunAtLoad`, optional
     `EnvironmentVariables` (`XDG_CONFIG_HOME`, `XDG_DATA_HOME` only when set),
     `ProcessType` `Background`, `Nice` `10`, `LowPriorityIO` `true`, and both
     `StandardOutPath` and `StandardErrorPath` pointing to
     `~/Library/Logs/xs-collect.log`.
   - `Install` creates the log file with `fsx.OpenPrivate` before loading the
     job (preserving existing contents), validates UTF-8 and XML 1.0 character
     validity before creating or writing anything, preserves existing directory
     modes, checks `launchctl print gui/<uid>` first (returning `ErrUnsupported`
     without writing when unavailable), ignores `bootout` failure, runs
     `enable`, and retries `bootstrap` up to 5 times spaced 1 second apart
     (stopping immediately when `ctx` ends). On failure it restores the prior
     plist (and reloads it with `bootstrap` using `context.WithoutCancel(ctx)`)
     or removes the newly created plist.
   - `Supported()` returns whether `launchctl print gui/<uid>` succeeds.

2. **Optional `Describe()` method:**
   - `timer.Describe(tm)` checks for an optional `Describe() string` method,
     matching how `timer.Supported(tm)` checks `Supported() bool`.
   - `internal/setup` uses it when non-empty and falls back to the existing
     Linux messages otherwise, keeping Linux output unchanged byte for byte.
   - `trackTimer` in `internal/cmd/setup.go` forwards `Describe()`.

3. **Shared program-path resolution (`internal/timer/program.go`):**
   - Both `Systemd` and `Launchd` call `resolveProgram`, taking the first
     candidate that refers to the same file (`os.SameFile`) as `os.Executable`,
     made absolute without following symlinks:
     1. `~/.local/bin/xs`
     2. `xs` found in `PATH`
     3. `os.Args[0]` when it contains `/`
     4. `os.Executable` itself.

4. **macOS test terminal (`internal/testkit/terminal_darwin.go`):**
   - Opens `/dev/ptmx`, calls `TIOCPTYGRANT`, `TIOCPTYUNLK`, and `TIOCPTYGNAME`
     (128-byte buffer) from `syscall`, opens the returned slave path, and writes
     the typed input. `terminal_other.go` now covers `!linux && !darwin`.

## Why

- `StartCalendarInterval` makes up for missed runs after sleep on laptops,
  whereas `StartInterval` waits another interval after waking.
- `launchctl bootout` returns before launchd finishes tearing down the previous
  job, so retrying `bootstrap` briefly avoids transient reinstall failures while
  preserving rollback safety.
- Validating XML 1.0 characters explicitly prevents `xml.EscapeText` from
  silently replacing control characters or invalid UTF-8 with U+FFFD in paths.
- Resolving the executable through symlinks avoids baking a versioned cellar
  path (such as `Cellar/xs/0.1.0/bin/xs`) into the timer job, which would
  silently stop working after an upgrade.
