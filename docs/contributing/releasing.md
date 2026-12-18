Status: current

# Releases

Development builds report `0.0.0-dev`. Published pre-alpha releases are listed in [CHANGELOG.md](../../CHANGELOG.md).

Releases follow semantic versioning:

- A patch release fixes a bug without changing the API.
- A minor release adds behavior that existing callers can ignore.
- A major release changes or removes behavior that callers rely on.

A release is a tag, `vMAJOR.MINOR.PATCH`, plus an entry in [CHANGELOG.md](../../CHANGELOG.md). Pushing a `v*` tag runs `.github/workflows/release.yml`, which runs `go test ./...` and the reference and docs checks, then builds `inbai` and `inbaid` for macOS (`arm64` and `amd64`), Linux (`amd64` and `arm64`), and Windows (`amd64`) with `-ldflags "-X github.com/Impakta-io/inbai/internal/version.Version=<version>"`, publishes the archives, `checksums.txt`, and rendered `inbai.rb` formula on a GitHub Release, and marks tags containing `-` as prereleases. A maintainer creates the tag.

## Homebrew tap

When the `HOMEBREW_TAP_TOKEN` repository secret is configured with write access to `keystonelabs-hub/homebrew-tap`, the release workflow commits the rendered `Formula/inbai.rb` to that tap automatically. To set up the tap once:

1. Create a public GitHub repository named `keystonelabs-hub/homebrew-tap`.
2. Add a repository secret `HOMEBREW_TAP_TOKEN` (fine-grained PAT with `Contents: Read and write` on `keystonelabs-hub/homebrew-tap`) to `keystonelabs-hub/inbai`.
3. Push a release tag (for example `v0.1.0`). Users can then install both binaries with `brew install keystonelabs-hub/tap/inbai`.

`packaging/homebrew/render.sh` renders `Formula/inbai.rb` from a version and `checksums.txt`.

## What beta promises

Beta versions are named `v0.1.0-beta.N`. This is what stays stable from one beta to the next, and what does not.

### Stable during beta

- The `/v1` routes in `api/openapi.yaml`.
- MCP tool names and arguments.
- `inbai` and `inbaid` commands and flags.
- The `INBAI_*` environment variables of `inbaid`.
- The fields of `config.json`.

One of these changes only in a release whose changelog entry has a bold **Upgrade:** line that says what to do.

### Can happen in any release

New routes, new optional fields, new MCP tools, and new commands and flags can appear in any release. Clients should ignore fields they do not know.

For `--json` output of the CLI, the only promise is that fields are only added.

### Experimental

These are outside the promise. They can change or go away between beta versions without an **Upgrade:** line:

- IMAP mode
- sign-in by URL for Claude and ChatGPT
- running several `inbaid` replicas

### Security fixes

Only the newest beta gets security fixes. Upgrade to get a fix.

### Before an upgrade

Back up first. The steps are in the [backup guide](../guides/backup.md).
