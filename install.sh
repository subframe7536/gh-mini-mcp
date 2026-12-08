#!/bin/sh
# Install or upgrade gh-mini-mcp (this mcp-auth-proxy fork with the built-in
# gh-mini backend) from GitHub Releases.
#
#   curl -fsSL https://raw.githubusercontent.com/subframe7536/mcp-auth-proxy/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/subframe7536/mcp-auth-proxy/main/install.sh | sh -s -- --version 0.3.0
#
# Options:
#   --version <ver>  Release to install, e.g. 0.3.0 or gh-mini-v0.3.0 (default: latest; env GH_MINI_MCP_VERSION)
#   --dir <path>     Install directory (default: /usr/local/bin; env INSTALL_DIR)
#   --no-restart     Do not restart systemd services that run the binary
#   --force          Reinstall even if the same version is already installed
#   -h, --help       Show this help
#
# On upgrade, active systemd services in /etc/systemd/system whose unit file
# references the installed binary path are restarted.
set -eu

REPO="subframe7536/mcp-auth-proxy"
NAME="gh-mini-mcp"
TAG_PREFIX="gh-mini-v"
VERSION="${GH_MINI_MCP_VERSION:-latest}"
INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"
RESTART=1
FORCE=0

say() { printf '%s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
usage() {
  cat <<'EOF'
Install or upgrade gh-mini-mcp from GitHub Releases.

Usage: install.sh [--version <ver>] [--dir <path>] [--no-restart] [--force]

  --version <ver>  Release to install, e.g. 0.3.0 (default: latest; env GH_MINI_MCP_VERSION)
  --dir <path>     Install directory (default: /usr/local/bin; env INSTALL_DIR)
  --no-restart     Do not restart systemd services that run the binary
  --force          Reinstall even if the same version is already installed
  -h, --help       Show this help

Pipe usage: curl -fsSL https://raw.githubusercontent.com/subframe7536/mcp-auth-proxy/main/install.sh | sh -s -- --help
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --version) [ $# -ge 2 ] || die "--version needs a value"; VERSION="$2"; shift 2 ;;
    --version=*) VERSION="${1#*=}"; shift ;;
    --dir) [ $# -ge 2 ] || die "--dir needs a value"; INSTALL_DIR="$2"; shift 2 ;;
    --dir=*) INSTALL_DIR="${1#*=}"; shift ;;
    --no-restart) RESTART=0; shift ;;
    --force) FORCE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die "unknown option: $1 (see --help)" ;;
  esac
done

command -v curl >/dev/null 2>&1 || die "curl is required"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) die "unsupported OS $(uname -s); download a binary from https://github.com/$REPO/releases" ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "unsupported architecture $(uname -m)" ;;
esac
case "$os-$arch" in
  linux-amd64|linux-arm64|darwin-arm64) ;;
  *) die "no prebuilt binary for $os-$arch; build from source (see GH_MINI.md)" ;;
esac
asset="$NAME-$os-$arch"

if [ "$VERSION" = "latest" ]; then
  latest_url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest") \
    || die "cannot reach GitHub to resolve the latest release"
  tag="${latest_url##*/}"
  case "$tag" in "$TAG_PREFIX"[0-9]*) ;; *) die "cannot resolve the latest release (got $latest_url)" ;; esac
else
  version="${VERSION#"$TAG_PREFIX"}"
  tag="$TAG_PREFIX${version#v}"
fi
version="${tag#"$TAG_PREFIX"}"
target="$INSTALL_DIR/$NAME"

tmp=$(mktemp -d 2>/dev/null || mktemp -d -t "$NAME")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' INT TERM

# Print "<name> <version>" from a binary. stdin is /dev/null and HOME/cache point
# into the temp dir, so a binary without --version cannot touch real state.
binary_version() {
  if command -v timeout >/dev/null 2>&1; then
    HOME="$tmp" REPO_CACHE_DIR="$tmp/cache" timeout 5 "$1" --version </dev/null 2>/dev/null || true
  else
    HOME="$tmp" REPO_CACHE_DIR="$tmp/cache" "$1" --version </dev/null 2>/dev/null || true
  fi
}

current=""
existed=0
if [ -x "$target" ]; then
  existed=1
  current=$(binary_version "$target")
  if [ "$current" = "$NAME $version" ] && [ "$FORCE" -eq 0 ]; then
    say "$NAME $version is already installed at $target (use --force to reinstall)"
    exit 0
  fi
fi

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d ' ' -f 1
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | cut -d ' ' -f 1
  else
    die "sha256sum or shasum is required to verify the download"
  fi
}

base="https://github.com/$REPO/releases/download/$tag"
say "Downloading $asset $tag ..."
curl -fsSL --retry 3 -o "$tmp/$asset" "$base/$asset" || die "download failed: $base/$asset"

if curl -fsSL --retry 3 -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" 2>/dev/null; then
  expected=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1 }' "$tmp/SHA256SUMS")
  [ -n "$expected" ] || die "SHA256SUMS has no entry for $asset"
  [ "$(sha256 "$tmp/$asset")" = "$expected" ] || die "checksum mismatch for $asset"
  say "Checksum verified."
else
  warn "release $tag has no SHA256SUMS; skipping checksum verification"
fi

chmod 755 "$tmp/$asset"
got=$(binary_version "$tmp/$asset")
if [ -n "$got" ] && [ "$got" != "$NAME $version" ]; then
  die "downloaded binary reports '$got', expected '$NAME $version'"
fi

SUDO=""
if [ "$(id -u)" -ne 0 ]; then
  if [ -d "$INSTALL_DIR" ] && [ -w "$INSTALL_DIR" ]; then
    :
  elif [ ! -e "$INSTALL_DIR" ] && mkdir -p "$INSTALL_DIR" 2>/dev/null; then
    :
  elif command -v sudo >/dev/null 2>&1; then
    SUDO="sudo"
    say "Using sudo to write to $INSTALL_DIR"
  else
    die "no write access to $INSTALL_DIR; rerun as root or pass --dir"
  fi
fi

$SUDO mkdir -p "$INSTALL_DIR"
# Copy next to the target, then rename: atomic, and safe while the old binary runs.
$SUDO cp "$tmp/$asset" "$target.new.$$"
$SUDO chmod 755 "$target.new.$$"
$SUDO mv -f "$target.new.$$" "$target"
if [ -n "$current" ]; then
  say "Upgraded $target: ${current#"$NAME "} -> $version"
elif [ "$existed" -eq 1 ]; then
  say "Replaced $target (previous version unknown) with $version"
else
  say "Installed $NAME $version to $target"
fi

if [ "$RESTART" -eq 1 ] && [ "$os" = "linux" ] && command -v systemctl >/dev/null 2>&1; then
  for unit_file in $(grep -l -F "$target" /etc/systemd/system/*.service 2>/dev/null || true); do
    unit=$(basename "$unit_file")
    if systemctl is-active --quiet "$unit"; then
      say "Restarting $unit ..."
      $SUDO systemctl restart "$unit"
      sleep 2
      if systemctl is-active --quiet "$unit"; then
        say "$unit is active."
      else
        warn "$unit failed to start; check: journalctl -u $unit -n 50"
        exit 1
      fi
    else
      say "$unit references $target but is not active; not restarting."
    fi
  done
fi

case ":$PATH:" in
  *":$INSTALL_DIR:"*) ;;
  *) warn "$INSTALL_DIR is not on PATH" ;;
esac
