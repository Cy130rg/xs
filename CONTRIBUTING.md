# Contributing to xs

Keep each change small and about one thing. In the change, say what was wrong and how you tried the fix. Ask before you
change `go.mod` or `go.sum`. After such a change, `go test ./scripts/release -run ThirdParty -update` writes
`THIRD_PARTY_LICENSES` anew.

This repository is a copy of the one we work in, so a pull request is brought over by hand. This is a one-person
project. I read everything, but I can't answer everything.

## Porting It to Another System

`xs` works on Linux and on Macs with Apple silicon.

We don't plan to make versions for other systems, such as Windows, ourselves, but an AI coding tool can help you make
one. Give it this repository and ask:

> Make `xs` work on Windows. What is missing: file locking (`internal/lock`),
> safe file opening (`internal/fsx` and `internal/source/worker`), files that
> only the user can read, a Task Scheduler timer next to
> `internal/timer/systemd.go` and `internal/timer/launchd.go`, and an installer.
> Follow `CONTRIBUTING.md`.

We haven't tried this. If you get it working, please share it.

## Making a Change

1. Read the package's `doc.go`. It says what the package is responsible for and what it must never do.
   [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) shows how the packages fit together, and
   [docs/decisions/](docs/decisions/) explains why.
2. Add a test that fails without your change. Tests use `internal/testkit`, with no network, no sockets and only
   made-up data.
3. Run all checks before you commit:
   - `go build ./...`
   - `go vet ./...`
   - `gofmt -l .` (must print nothing)
   - `go test -race -count=1 ./...`
   - `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /dev/null ./...`
   - `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /dev/null ./...`
   - `CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -o /dev/null ./...`
   - `grep -rnE 'TODO|t\.Skip|panic\(' --include='*.go' .` (must print nothing)

## Patterns to Copy

1. **For a command,** look at [internal/cmd/where.go](internal/cmd/where.go). It parses flags with `flag`, calls one
   package, prints text or `--json` with `core.Notice`, and returns exit code `0`, `1` or `2`.
2. **For an interface with a working fake,** look at [internal/source/source.go](internal/source/source.go) and
   [internal/source/fake/fake.go](internal/source/fake/fake.go).
3. **For a pure function with table tests,** look at [internal/core/id.go](internal/core/id.go) and
   [internal/core/id_test.go](internal/core/id_test.go).
4. **For private file operations,** look at [internal/fsx/fsx.go](internal/fsx/fsx.go). Always use `fsx` to create
   files and folders, to write atomically and to open files safely.
5. **For the SQLite database,** look at [internal/index/open.go](internal/index/open.go). It uses a rollback journal, a
   busy timeout, `0600` mode and both secure-delete settings, and it checks the schema version before the first write.

## Releasing

If you are a maintainer, see [docs/releasing.md](docs/releasing.md).
