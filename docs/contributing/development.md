Status: current

# Development

## Prerequisites

- Go 1.27.4 or newer
- Git
- `make`, on macOS and Linux

Windows builds use the `go` commands below. `make` is not required there.

## Setup

```sh
git clone https://github.com/keystonelabs-hub/inbai.git
cd inbai
make build test lint docs-check
```

`make lint` needs golangci-lint v2.15.0:

```sh
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
```

`make lint` finds `golangci-lint` on `PATH` or in `$(go env GOPATH)/bin`, so it works with the GNU Make 3.81 that macOS ships. If it is in neither, the target prints the install command above.

## Windows

```sh
go build -o bin/inbai.exe ./cmd/inbai
go build -o bin/inbaid.exe ./cmd/inbaid
go test ./...
go run ./tools/reference -check
go run ./tools/docscheck
golangci-lint run ./...
```

## What the binaries do

`bin/inbai version` prints `inbai 0.0.0-dev`, and `bin/inbai help` lists the commands. `inbai init` bootstraps Stalwart, `inbai domain add` prints its DNS records, `inbai doctor` checks the host, and `inbai inbox create` creates an address. `bin/inbaid version` prints `inbaid 0.0.0-dev` and `inbaid serve` listens for the HTTP API.

## Branches

Start from the latest `main`. Create a branch named `<type>/<summary>` before the first commit. `type` is `feat`, `fix`, `docs`, `refactor`, `test`, `chore`, or `spike`. `summary` is two to five lowercase words joined by hyphens. Push that branch and open a pull request. GitHub rejects a push to `main`.

## Where a change goes

Read [AGENTS.md](../../AGENTS.md). It maps each directory to the job it owns.

A behavior change updates the doc that describes it in the same pull request. A feature that is not built yet stays an outline with `Status: planned`.

## Formatting

`make fmt` runs `gofmt`. The editor config in `.editorconfig` matches that.

## Continuous integration

On every push to `main` and on every pull request, CI builds and tests on Linux, macOS, and Windows, runs `make` on Linux, runs golangci-lint v2.15.0, and checks Markdown. A pull request is rejected when a commit has no `Signed-off-by` trailer.
