Status: current

# Releases

Development builds report `0.0.0-dev`. Published pre-alpha releases are listed in [CHANGELOG.md](../../CHANGELOG.md).

Releases follow semantic versioning:

- A patch release fixes a bug without changing the API.
- A minor release adds behavior that existing callers can ignore.
- A major release changes or removes behavior that callers rely on.

## Before each tag

Do these steps in order. Use the same commit for every step.

1. The release pull request is merged, and CI on `main` is green.
2. Run the real-Stalwart test on the commit you will tag. Use a machine with Docker where ports 25, 8443, 8080 and 8787 are free:

   ```sh
   INBAI_INTEGRATION=1 go test ./test/integration -count=1 -timeout 10m
   ```

   It must print `ok`. A skip is not a pass. Never run it on a machine that runs a real inbAI or another mail server. During the run, port 25 is open on every network interface, so do not run it on a server on the public internet.
3. Sync the docs to the website. In a checkout of the [website repository](https://github.com/keystonelabs-hub/inbai-website), run these from the `handbook` folder:

   ```sh
   cd handbook
   node sync.mjs <path to inbai at that commit>
   npm ci
   SITE_URL=https://inbai.org npm run build
   SITE_URL=https://inbai.org npm run check
   ```

   Open the sync pull request. It must be open and green before you tag. Merge it right after the release is published.
4. Write the commit and both results where the release is tracked. Then create the tag.

## Tag and publish

A release is a tag, `vMAJOR.MINOR.PATCH`, plus an entry in [CHANGELOG.md](../../CHANGELOG.md). Pushing a `v*` tag runs `.github/workflows/release.yml`, which runs `go test ./...` and the reference and docs checks, then builds `inbai` and `inbaid` for macOS (`arm64` and `amd64`), Linux (`amd64` and `arm64`), and Windows (`amd64`) with `-ldflags "-X github.com/Impakta-io/inbai/internal/version.Version=<version>"`, publishes the archives, `checksums.txt`, and rendered `inbai.rb` formula on a GitHub Release, and marks tags containing `-` as prereleases. A maintainer creates the tag.

## Homebrew tap

When the `HOMEBREW_TAP_TOKEN` repository secret is configured with write access to `Impakta-io/homebrew-tap`, the release workflow commits the rendered `Formula/inbai.rb` to that tap automatically. To set up the tap once:

1. Create a public GitHub repository named `Impakta-io/homebrew-tap`.
2. Add a repository secret `HOMEBREW_TAP_TOKEN` (fine-grained PAT with `Contents: Read and write` on `Impakta-io/homebrew-tap`) to `Impakta-io/inbai`.
3. Push a release tag (for example `v0.1.0`). Users can then install both binaries with `brew install impakta-io/tap/inbai`.

`packaging/homebrew/render.sh` renders `Formula/inbai.rb` from a version and `checksums.txt`.

Pre-alpha tags may exist before the API is stable. They are marked as such in the changelog, and callers should not depend on them.
