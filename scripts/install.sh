#!/bin/sh
# Install a published Linux amd64 release after verifying its SHA-256 checksum.
set -eu

REPO=zylen-det/really-light-agent
VERSION=${RLA_VERSION:-latest}
DEST=${RLA_INSTALL_DIR:-"${HOME:?HOME must be set}/.local/bin"}
case "$(uname -s):$(uname -m)" in
  Linux:x86_64|Linux:amd64) asset=rla-linux-amd64 ;;
  *) echo "Unsupported platform: $(uname -s) $(uname -m). Release binaries are available for Linux and Windows amd64." >&2; exit 1 ;;
esac
case "$VERSION" in
  latest) base="https://github.com/$REPO/releases/latest/download" ;;
  *) case "$VERSION" in *[!a-zA-Z0-9._-]*|'') echo 'Invalid RLA_VERSION' >&2; exit 1;; esac
     base="https://github.com/$REPO/releases/download/$VERSION" ;;
esac
command -v curl >/dev/null 2>&1 || { echo 'curl is required' >&2; exit 1; }
command -v sha256sum >/dev/null 2>&1 || { echo 'sha256sum is required' >&2; exit 1; }
tmp=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
curl --fail --location --silent --show-error "$base/$asset" -o "$tmp/$asset"
curl --fail --location --silent --show-error "$base/SHA256SUMS.txt" -o "$tmp/SHA256SUMS.txt"
expected=$(awk -v file="$asset" '$2 == file || $2 == "*" file {print $1}' "$tmp/SHA256SUMS.txt")
case "$expected" in *[!0-9a-fA-F]*|'') echo 'Missing or invalid checksum' >&2; exit 1;; esac
[ "${#expected}" -eq 64 ] || { echo 'Invalid checksum length' >&2; exit 1; }
actual=$(sha256sum "$tmp/$asset"); actual=${actual%% *}
[ "$actual" = "$expected" ] || { echo 'Checksum verification failed' >&2; exit 1; }
mkdir -p "$DEST"
install -m 0755 "$tmp/$asset" "$DEST/rla"
echo "Installed rla to $DEST/rla"
case ":${PATH:-}:" in *":$DEST:"*) ;; *) echo "Add $DEST to your PATH to run rla.";; esac
