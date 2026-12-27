#!/bin/sh
# Install the Answerbit CLI binary from GitHub Releases without requiring sudo.
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/answerbit-ai/answerbit-cli/main/scripts/install.sh | sh
#   VERSION=v0.1.0 INSTALL_DIR=/usr/local/bin sh install.sh
set -eu

REPO="${ANSWERBIT_REPO:-answerbit-ai/answerbit-cli}"
BINARY="answerbit"
INSTALL_DIR="${INSTALL_DIR:-$HOME/.local/bin}"
VERSION="${VERSION:-latest}"

need_cmd() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "error: required command '$1' not found" >&2
    exit 1
  fi
}

detect_os() {
  os="$(uname -s | tr '[:upper:]' '[:lower:]')"
  case "$os" in
    darwin) echo "darwin" ;;
    linux) echo "linux" ;;
    *)
      echo "error: unsupported OS '$os' (download Windows archives from GitHub Releases)" >&2
      exit 1
      ;;
  esac
}

detect_arch() {
  arch="$(uname -m)"
  case "$arch" in
    x86_64 | amd64) echo "amd64" ;;
    arm64 | aarch64) echo "arm64" ;;
    *)
      echo "error: unsupported architecture '$arch'" >&2
      exit 1
      ;;
  esac
}

resolve_version() {
  if [ "$VERSION" != "latest" ]; then
    echo "$VERSION"
    return
  fi
  # Resolve via the HTML /releases/latest redirect first so shared NAT/CI IPs
  # do not hit GitHub's 60 req/hr unauthenticated REST API rate limit.
  effective_url="$(curl -fsSL -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest" 2>/dev/null || true)"
  case "$effective_url" in
    */releases/tag/*)
      tag="${effective_url##*/}"
      if [ -n "$tag" ]; then
        echo "$tag"
        return
      fi
      ;;
  esac
  tag="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" \
    | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' \
    | head -n 1)"
  if [ -z "$tag" ]; then
    echo "error: failed to resolve latest release tag from ${REPO}" >&2
    exit 1
  fi
  echo "$tag"
}

verify_checksum() {
  file_path="$1"
  expected="$2"
  if command -v sha256sum >/dev/null 2>&1; then
    actual="$(sha256sum "$file_path" | awk '{print $1}')"
  elif command -v shasum >/dev/null 2>&1; then
    actual="$(shasum -a 256 "$file_path" | awk '{print $1}')"
  elif [ "${ANSWERBIT_SKIP_CHECKSUM:-0}" = "1" ]; then
    echo "warning: skipping SHA256 verification because ANSWERBIT_SKIP_CHECKSUM=1" >&2
    return 0
  else
    echo "error: sha256sum or shasum is required to verify download integrity" >&2
    echo "       install coreutils/perl or set ANSWERBIT_SKIP_CHECKSUM=1 to override" >&2
    exit 1
  fi
  if [ "$actual" != "$expected" ]; then
    echo "error: checksum mismatch for $(basename "$file_path")" >&2
    exit 1
  fi
}

main() {
  need_cmd curl
  need_cmd tar

  os="$(detect_os)"
  arch="$(detect_arch)"
  tag="$(resolve_version)"
  ver="${tag#v}"

  archive="${BINARY}_${ver}_${os}_${arch}.tar.gz"
  base_url="https://github.com/${REPO}/releases/download/${tag}"

  tmpdir="$(mktemp -d)"
  trap 'rm -rf "$tmpdir"' EXIT INT TERM

  echo "Downloading ${BINARY} ${tag} (${os}/${arch})..." >&2
  curl -fsSL "${base_url}/${archive}" -o "${tmpdir}/${archive}"
  curl -fsSL "${base_url}/checksums.txt" -o "${tmpdir}/checksums.txt"

  expected="$(awk -v f="$archive" '$2 == f {print $1}' "${tmpdir}/checksums.txt")"
  if [ -z "$expected" ]; then
    echo "error: checksum entry for ${archive} not found in checksums.txt" >&2
    exit 1
  fi
  verify_checksum "${tmpdir}/${archive}" "$expected"

  tar -xzf "${tmpdir}/${archive}" -C "$tmpdir"
  mkdir -p "$INSTALL_DIR"
  install -m 0755 "${tmpdir}/${BINARY}" "${INSTALL_DIR}/${BINARY}"

  echo "Installed ${BINARY} ${tag} to ${INSTALL_DIR}/${BINARY}" >&2
  case ":${PATH}:" in
    *":${INSTALL_DIR}:"*) ;;
    *)
      echo "Add ${INSTALL_DIR} to your PATH:" >&2
      echo "  export PATH=\"${INSTALL_DIR}:\$PATH\"" >&2
      ;;
  esac
}

main "$@"
