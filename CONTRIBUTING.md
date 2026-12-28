# Contributing to xs

Keep a change small and about one thing. Say in it what was wrong and how you
tried the fix. Do not change `go.mod` or `go.sum` without asking first; after
such a change, `go test ./scripts/release -run ThirdParty -update` writes
`THIRD_PARTY_LICENSES` anew.

This repository is a copy of the one we work in, so a pull request is brought
over by hand. This is a one-person project: I read everything, but I can't
answer everything.

## Porting It to Another System

`xs` works on Linux and on Macs with Apple silicon.

We don't plan versions for other systems, such as Windows, ourselves, but an AI
coding tool can help you make one. Give it this repository and ask:

> Make `xs` work on Windows. What is missing: file locking (`internal/lock`),
> safe file opening (`internal/fsx` and `internal/source/worker`), files that
> only the user can read, a Task Scheduler timer next to
> `internal/timer/systemd.go` and `internal/timer/launchd.go`, and an installer.
> Follow `CONTRIBUTING.md`.

We haven't tried this. If you get it working, please share it.

## Making a Change

1. Read the package's `doc.go`: it says what the package is responsible for and
   what it must never do. [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) shows how
   the packages fit together, [docs/decisions/](docs/decisions/) why.
2. Add a test that fails without your change. Tests use `internal/testkit`: no
   network, no sockets, only made-up data.
3. Run all checks before committing:
   - `go build ./...`
   - `go vet ./...`
   - `gofmt -l .` (must print nothing)
   - `go test -race -count=1 ./...`
   - `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /dev/null ./...`
   - `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /dev/null ./...`
   - `CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -o /dev/null ./...`
   - `grep -rnE 'TODO|t\.Skip|panic\(' --include='*.go' .` (must print nothing)

## Patterns to Copy

1. **A command:** [internal/cmd/where.go](internal/cmd/where.go) — parses flags
   with `flag`, calls one package, emits text or `--json` with `core.Notice`,
   returns exit code `0`, `1`, or `2`.
2. **An interface with a working fake:** [internal/source/source.go](internal/source/source.go)
   and [internal/source/fake/fake.go](internal/source/fake/fake.go).
3. **A pure function with table tests:** [internal/core/id.go](internal/core/id.go)
   and [internal/core/id_test.go](internal/core/id_test.go).
4. **Private file operations:** [internal/fsx/fsx.go](internal/fsx/fsx.go) —
   always use `fsx` for creating files/folders, atomic writes, and safe opens.
5. **The SQLite database:** [internal/index/open.go](internal/index/open.go) —
   rollback journal, busy timeout, `0600` mode, both secure-delete settings,
   and a schema version check before the first write.

## Releasing

For maintainers: [docs/releasing.md](docs/releasing.md).
