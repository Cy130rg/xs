# 013: Package Guide Discovery and Linux Timer Condition

## Decision

1. **Export `timer.ResolveProgram`:**
   - Rename `resolveProgram` in `internal/timer/program.go` to `ResolveProgram`
     and reuse it from `internal/cmd/setup.go` (instead of adding a second path
     resolver). `Systemd` and `Launchd` call the exported function.
2. **Look up the AI guide in two places (`internal/cmd/setup.go`):**
   - `offerToTellAI` checks in order and names the first existing non-directory
     file:
     1. `~/.local/lib/xs/docs/for-your-ai.md`, written with `~` (preserving
        existing release installs and documentation wording);
     2. `../share/xs/docs/for-your-ai.md` relative to the directory of
        `timer.ResolveProgram`, written as a full, clean path (for example
        `/usr/share/xs/docs/for-your-ai.md` for `/usr/bin/xs`).
   - When neither exists, the sentence naming the guide is omitted.
3. **Stop the Linux timer when the program is gone (`internal/timer/systemd.go`):**
   - `renderTimer` writes `ConditionPathExists=PROGRAM` under `[Unit]` in
     `xs-collect.timer`, using the same resolved `program` path as `ExecStart`
     in `xs-collect.service`.
   - `%` is doubled to `%%`, and the path is written without quotes.
   - If the path is empty or contains any control character (`unicode.IsControl`),
     the `ConditionPathExists=` line is omitted.
   - The condition is placed on the timer unit, not on the service unit.

## Why

- Packages installed via Debian or Homebrew place the guide under
  `../share/xs/docs/for-your-ai.md` rather than `~/.local/lib/xs/docs/`.
  Reusing `timer.ResolveProgram` keeps symlinked `bin/xs` paths intact so
  versioned package directories (such as a Homebrew cellar folder) do not appear
  in the instructions text.
- Without `ConditionPathExists=` on `xs-collect.timer`, removing a package
  leaves a user timer enabled that fails every 15 minutes at every login.
  Placing the condition on the timer instead of the service avoids systemd
  versions that repeatedly restart a timer whose service condition fails.
- Doubling `%` prevents systemd specifier expansion, omitting quotes matches
  systemd's `ConditionPathExists=` syntax, and skipping paths with control
  characters prevents injecting extra unit directives.
