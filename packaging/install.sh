#!/bin/sh
# Copyright 2026 Impakta-io
# SPDX-License-Identifier: Apache-2.0
#
# Installs the inbai and inbaid release binaries from GitHub Releases.
# Run with --help for usage.

set -eu

REPO="keystonelabs-hub/inbai"
DEFAULT_BASE_URL="https://github.com/${REPO}/releases/download"
DEFAULT_API_URL="https://api.github.com/repos/${REPO}/releases?per_page=1"
API_URL="${INBAI_API_URL:-$DEFAULT_API_URL}"

VERSION="${INBAI_VERSION:-}"
PREFIX="${INBAI_PREFIX:-/usr/local/bin}"
BASE_URL="${INBAI_BASE_URL:-$DEFAULT_BASE_URL}"
DOCKER=0
DRY_RUN=0
TMP=""

usage() {
  cat <<USAGE
Usage: install.sh [--version X.Y.Z] [--prefix DIR] [--docker] [--dry-run]

Installs inbai and inbaid from the project's GitHub Releases.

  --version VERSION  Release to install (default: newest; or set INBAI_VERSION).
  --prefix DIR       Directory that receives the binaries
                     (default: /usr/local/bin; or set INBAI_PREFIX).
  --docker           On Linux, install Docker Engine with Docker's official
                     convenience script if Docker is missing.
  --dry-run          Print every action without downloading, writing, or
                     running anything privileged.
  -h, --help         Show this help.
USAGE
}

say() { printf '%s\n' "$*"; }
fail() { printf 'install.sh: error: %s\n' "$*" >&2; exit 1; }

check_version() {
  case "$VERSION" in
    *[!0-9A-Za-z.+-]*) fail "invalid version: $VERSION" ;;
  esac
}

cleanup() {
  if [ -n "$TMP" ]; then
    rm -rf "$TMP"
  fi
}
main() {
  trap cleanup EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  while [ "$#" -gt 0 ]; do
    case "$1" in
      --version)
        [ "$#" -ge 2 ] || fail "--version needs a value"
        VERSION="$2"; shift 2 ;;
      --version=*) VERSION="${1#--version=}"; shift ;;
      --prefix)
        [ "$#" -ge 2 ] || fail "--prefix needs a value"
        PREFIX="$2"; shift 2 ;;
      --prefix=*) PREFIX="${1#--prefix=}"; shift ;;
      --docker) DOCKER=1; shift ;;
      --dry-run) DRY_RUN=1; shift ;;
      -h|--help) usage; exit 0 ;;
      *) usage >&2; fail "unknown argument: $1" ;;
    esac
  done

  VERSION="${VERSION#v}"
  if [ -n "$VERSION" ]; then
    check_version
  fi
  [ -n "$PREFIX" ] || fail "--prefix must not be empty"

  # Platform detection. INBAI_OS and INBAI_ARCH override uname for tests.
  os_raw="${INBAI_OS:-$(uname -s)}"
  arch_raw="${INBAI_ARCH:-$(uname -m)}"
  case "$os_raw" in
    Linux|linux) OS=linux ;;
    Darwin|darwin) OS=darwin ;;
    *) fail "unsupported operating system: $os_raw (supported: Linux, macOS)" ;;
  esac
  case "$arch_raw" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) fail "unsupported architecture: $arch_raw (supported: amd64, arm64)" ;;
  esac
  if [ "$DOCKER" -eq 1 ] && [ "$OS" != linux ]; then
    fail "--docker is supported on Linux only"
  fi

  # Downloads use HTTPS only. A file:// base URL exists for tests.
  case "$BASE_URL" in
    https://*) CURL_PROTO='=https' ;;
    file://*) CURL_PROTO='=file' ;;
    *) fail "INBAI_BASE_URL must start with https:// (or file:// for tests)" ;;
  esac

  fetch() {
    curl --fail --location --proto "$CURL_PROTO" --tlsv1.2 --silent --show-error \
      --output "$2" "$1"
  }

  sha256_of() {
    if command -v sha256sum >/dev/null 2>&1; then
      sha256sum "$1" | awk '{ print $1 }'
    elif command -v shasum >/dev/null 2>&1; then
      shasum -a 256 "$1" | awk '{ print $1 }'
    else
      fail "need sha256sum or shasum to verify the download"
    fi
  }

  if [ "$DRY_RUN" -eq 1 ]; then
    say "dry run: nothing is downloaded, written, or run"
  fi
  say "platform: ${OS}/${ARCH}"

  # Resolve the version. The releases list includes prereleases, which the
  # /releases/latest endpoint skips.
  if [ -z "$VERSION" ]; then
    if [ "$DRY_RUN" -eq 1 ]; then
      say "would look up the newest release at ${API_URL}"
      VERSION="<latest>"
    else
      command -v curl >/dev/null 2>&1 || fail "curl is required"
      TMP="$(mktemp -d)"
      case "$API_URL" in
        https://*) api_proto='=https' ;;
        file://*) api_proto='=file' ;;
        *) fail "INBAI_API_URL must start with https:// (or file:// for tests)" ;;
      esac
      curl --fail --location --proto "$api_proto" --tlsv1.2 --silent --show-error \
        --output "$TMP/releases.json" "$API_URL"
      VERSION="$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"v\{0,1\}\([^"]*\)".*/\1/p' \
        "$TMP/releases.json" | head -n 1)"
      [ -n "$VERSION" ] || fail "could not determine the newest release; pass --version"
      check_version
    fi
  fi

  ARCHIVE="inbai_${VERSION}_${OS}_${ARCH}.tar.gz"
  RELEASE_URL="${BASE_URL}/v${VERSION}"

  # Privilege: sudo only when the install directory is not writable.
  nearest="$PREFIX"
  while [ ! -d "$nearest" ]; do
    parent="$(dirname "$nearest")"
    [ "$parent" != "$nearest" ] || break
    nearest="$parent"
  done
  SUDO=""
  if [ ! -w "$nearest" ] && [ "$(id -u)" -ne 0 ]; then
    if command -v sudo >/dev/null 2>&1; then
      SUDO="sudo"
    elif [ "$DRY_RUN" -eq 0 ]; then
      fail "${PREFIX} is not writable and sudo is not available; use --prefix or run as root"
    fi
  fi

  if [ "$DRY_RUN" -eq 1 ]; then
    say "would download ${RELEASE_URL}/${ARCHIVE}"
    say "would download ${RELEASE_URL}/checksums.txt"
    say "would verify the SHA-256 of ${ARCHIVE} against checksums.txt"
    say "would extract inbai and inbaid from ${ARCHIVE}"
    if [ -n "$SUDO" ]; then
      say "would run with sudo: install inbai and inbaid into ${PREFIX}"
    else
      say "would install inbai and inbaid into ${PREFIX}"
    fi
  else
    command -v curl >/dev/null 2>&1 || fail "curl is required"
    command -v tar >/dev/null 2>&1 || fail "tar is required"
    [ -n "$TMP" ] || TMP="$(mktemp -d)"
    say "downloading ${ARCHIVE}"
    fetch "${RELEASE_URL}/${ARCHIVE}" "$TMP/$ARCHIVE" || fail "could not download ${RELEASE_URL}/${ARCHIVE}"
    fetch "${RELEASE_URL}/checksums.txt" "$TMP/checksums.txt" || fail "could not download ${RELEASE_URL}/checksums.txt"

    want="$(awk -v f="$ARCHIVE" '$2 == f || $2 == ("*" f) || $2 == ("./" f) { print $1; exit }' "$TMP/checksums.txt")"
    [ -n "$want" ] || fail "checksums.txt has no line for ${ARCHIVE}; refusing to install"
    got="$(sha256_of "$TMP/$ARCHIVE")"
    want="$(printf '%s' "$want" | tr 'A-F' 'a-f')"
    if [ "$got" != "$want" ]; then
      fail "SHA-256 mismatch for ${ARCHIVE} (expected ${want}, got ${got}); refusing to install"
    fi
    say "verified SHA-256 ${got}"

    mkdir "$TMP/extract"
    tar -xzf "$TMP/$ARCHIVE" -C "$TMP/extract" inbai inbaid
    if [ -n "$SUDO" ]; then
      say "installing into ${PREFIX} with sudo"
    else
      say "installing into ${PREFIX}"
    fi
    $SUDO mkdir -p "$PREFIX"
    $SUDO install -m 0755 "$TMP/extract/inbai" "$PREFIX/inbai"
    $SUDO install -m 0755 "$TMP/extract/inbaid" "$PREFIX/inbaid"
  fi

  # Docker Engine and the Compose plugin.
  if [ "$DRY_RUN" -eq 1 ]; then
    say "would check for Docker Engine and the Compose plugin (docker compose version)"
    if [ "$DOCKER" -eq 1 ]; then
      say "would download https://get.docker.com to a temporary file and run it with sh as root if Docker is missing"
    fi
  else
    docker_ok=0
    if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
      docker_ok=1
    fi
    if [ "$docker_ok" -eq 1 ]; then
      say "Docker Engine and the Compose plugin found"
    elif [ "$DOCKER" -eq 1 ]; then
      say "installing Docker with Docker's official convenience script"
      curl --fail --location --proto '=https' --tlsv1.2 --silent --show-error \
        --output "$TMP/get-docker.sh" https://get.docker.com
      if [ "$(id -u)" -eq 0 ]; then
        sh "$TMP/get-docker.sh"
      elif command -v sudo >/dev/null 2>&1; then
        sudo sh "$TMP/get-docker.sh"
      else
        fail "installing Docker needs root or sudo"
      fi
    else
      say "Docker Engine or the Compose plugin is missing."
      if [ "$OS" = linux ]; then
        say "Next step: run this script again with --docker to install Docker,"
        say "or follow https://docs.docker.com/engine/install/"
      else
        say "Next step: install Docker Desktop, or run the server on a Linux host."
      fi
    fi
  fi

  say ""
  if [ "$DRY_RUN" -eq 1 ]; then
    say "dry run complete."
  else
    say "installed inbai and inbaid ${VERSION} in ${PREFIX}"
  fi
  say "Next: inbai init --public --domain <your-domain>"
  if [ "$OS" = linux ]; then
    say "To run inbaid as a service, see docs/guides/install.md."
  fi
}

# Nothing runs until the whole file has been read.
main "$@"
