#!/bin/sh
# Install, upgrade or uninstall gh-mini-mcp (mcp-auth-proxy fork with the
# built-in gh-mini backend) from GitHub Releases.
#
#   curl -fsSL https://raw.githubusercontent.com/subframe7536/gh-mini-mcp/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/subframe7536/gh-mini-mcp/main/install.sh | sh -s -- upgrade
#   curl -fsSL https://raw.githubusercontent.com/subframe7536/gh-mini-mcp/main/install.sh | sh -s -- uninstall
#
# Run with --help for all commands and options.
set -eu

REPO="${GH_MINI_MCP_REPO:-subframe7536/gh-mini-mcp}"
NAME="gh-mini-mcp"
TAG_PREFIX="gh-mini-v"
VERSION="${GH_MINI_MCP_VERSION:-latest}"
INSTALL_DIR="${INSTALL_DIR:-/usr/local/bin}"
UNIT_DIR="/etc/systemd/system"
COMMAND=""
RESTART=1
FORCE=0
PURGE=0
SKIP_CHECKSUM=0

say() { printf '%s\n' "$*"; }
warn() { printf 'warning: %s\n' "$*" >&2; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Install, upgrade or uninstall gh-mini-mcp from GitHub Releases.

Usage: install.sh [install|upgrade|uninstall] [options]

Commands:
  install    Install gh-mini-mcp (default). If it is already installed, the
             requested version replaces it; the same version is a no-op.
  upgrade    Upgrade an existing installation to the latest (or --version)
             release. Fails if gh-mini-mcp is not installed.
  uninstall  Stop and disable systemd services that run gh-mini-mcp, then
             remove the binary. Config and data are listed, not deleted.

Options:
  --version <ver>  Release to install, e.g. 0.4.0 (default: latest; env GH_MINI_MCP_VERSION)
  --dir <path>     Install directory (default: /usr/local/bin; env INSTALL_DIR)
  --no-restart     install/upgrade: do not restart systemd services using the binary
  --force          install/upgrade: reinstall even if the same version is installed
  --skip-checksum  install/upgrade: allow install when SHA256SUMS is unavailable
  --purge          uninstall: also delete the systemd unit files of those services
  -h, --help       Show this help

Services are the units in /etc/systemd/system whose unit file references the
installed binary path; they are restarted after install/upgrade.

Pipe usage: curl -fsSL https://raw.githubusercontent.com/subframe7536/gh-mini-mcp/main/install.sh | sh -s -- <command> [options]
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    install|upgrade|uninstall)
      [ -z "$COMMAND" ] || die "only one command allowed (got $COMMAND and $1)"
      COMMAND="$1"; shift ;;
    --version) [ $# -ge 2 ] || die "--version needs a value"; VERSION="$2"; shift 2 ;;
    --version=*) VERSION="${1#*=}"; shift ;;
    --dir) [ $# -ge 2 ] || die "--dir needs a value"; INSTALL_DIR="$2"; shift 2 ;;
    --dir=*) INSTALL_DIR="${1#*=}"; shift ;;
    --no-restart) RESTART=0; shift ;;
    --force) FORCE=1; shift ;;
    --skip-checksum) SKIP_CHECKSUM=1; shift ;;
    --purge) PURGE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die "unknown argument: $1 (see --help)" ;;
  esac
done
COMMAND="${COMMAND:-install}"
[ "$PURGE" -eq 0 ] || [ "$COMMAND" = "uninstall" ] || die "--purge only applies to uninstall"

target="$INSTALL_DIR/$NAME"
os=$(uname -s)

tmp=$(mktemp -d 2>/dev/null || mktemp -d -t "$NAME")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' INT TERM

# Run privileged commands with sudo when needed. $1 is a path that must be writable.
SUDO=""
need_root_for() {
  [ "$(id -u)" -eq 0 ] && return 0
  if [ -w "$1" ] || { [ ! -e "$1" ] && mkdir -p "$1" 2>/dev/null; }; then
    return 0
  fi
  command -v sudo >/dev/null 2>&1 || die "no write access to $1; rerun as root or pass --dir"
  SUDO="sudo"
  say "Using sudo for $1"
}

has_systemd() {
  [ "$os" = "Linux" ] && command -v systemctl >/dev/null 2>&1 && [ -d "$UNIT_DIR" ]
}

# Unit files in $UNIT_DIR that reference the installed binary path.
units_using_binary() {
  has_systemd || return 0
  grep -l -F -- "$target" "$UNIT_DIR"/*.service 2>/dev/null || true
}

# Print "<name> <version>" from a binary. stdin is /dev/null and HOME/cache point
# into the temp dir, so a binary without --version cannot touch real state.
binary_version() {
  if command -v timeout >/dev/null 2>&1; then
    HOME="$tmp" REPO_CACHE_DIR="$tmp/cache" timeout 5 "$1" --version </dev/null 2>/dev/null || true
  else
    HOME="$tmp" REPO_CACHE_DIR="$tmp/cache" "$1" --version </dev/null 2>/dev/null || true
  fi
}

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d ' ' -f 1
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | cut -d ' ' -f 1
  else
    die "sha256sum or shasum is required to verify the download"
  fi
}

restart_services() {
  [ "$RESTART" -eq 1 ] || return 0
  for unit_file in $(units_using_binary); do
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
}

do_install() {
  command -v curl >/dev/null 2>&1 || die "curl is required"
  case "$os" in
    Linux) goos=linux ;;
    Darwin) goos=darwin ;;
    *) die "unsupported OS $os; download a binary from https://github.com/$REPO/releases" ;;
  esac
  case "$(uname -m)" in
    x86_64|amd64) goarch=amd64 ;;
    aarch64|arm64) goarch=arm64 ;;
    *) die "unsupported architecture $(uname -m)" ;;
  esac
  case "$goos-$goarch" in
    linux-amd64|linux-arm64|darwin-arm64) ;;
    *) die "no prebuilt binary for $goos-$goarch; build from source (see GH_MINI.md)" ;;
  esac
  asset="$NAME-$goos-$goarch"

  existed=0
  current=""
  if [ -x "$target" ]; then
    existed=1
    current=$(binary_version "$target")
  elif [ "$COMMAND" = "upgrade" ]; then
    die "$NAME is not installed at $target; run 'install' first (or pass --dir)"
  fi

  if [ "$VERSION" = "latest" ]; then
    latest_url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest") \
      || die "cannot reach GitHub to resolve the latest release"
    tag="${latest_url##*/}"
    case "$tag" in "$TAG_PREFIX"[0-9]*) ;; *) die "cannot resolve the latest release of $REPO (got $latest_url)" ;; esac
  else
    v="${VERSION#"$TAG_PREFIX"}"
    tag="$TAG_PREFIX${v#v}"
  fi
  version="${tag#"$TAG_PREFIX"}"

  if [ "$current" = "$NAME $version" ] && [ "$FORCE" -eq 0 ]; then
    say "$NAME $version is already installed at $target (use --force to reinstall)"
    return 0
  fi

  base="https://github.com/$REPO/releases/download/$tag"
  say "Downloading $asset $tag ..."
  curl -fsSL --retry 3 -o "$tmp/$asset" "$base/$asset" || die "download failed: $base/$asset"
  if curl -fsSL --retry 3 -o "$tmp/SHA256SUMS" "$base/SHA256SUMS" 2>/dev/null; then
    expected=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1 }' "$tmp/SHA256SUMS")
    [ -n "$expected" ] || die "SHA256SUMS has no entry for $asset"
    [ "$(sha256 "$tmp/$asset")" = "$expected" ] || die "checksum mismatch for $asset"
    say "Checksum verified."
  elif [ "$SKIP_CHECKSUM" -eq 1 ]; then
    warn "release $tag has no SHA256SUMS; skipping checksum verification (--skip-checksum)"
  else
    die "failed to download SHA256SUMS for $tag (pass --skip-checksum to bypass)"
  fi
  chmod 755 "$tmp/$asset"
  got=$(binary_version "$tmp/$asset")
  if [ -n "$got" ] && [ "$got" != "$NAME $version" ]; then
    die "downloaded binary reports '$got', expected '$NAME $version'"
  fi

  need_root_for "$INSTALL_DIR"
  $SUDO mkdir -p "$INSTALL_DIR"
  # Copy next to the target, then rename: atomic, and safe while the old binary runs.
  staged=$($SUDO mktemp "$INSTALL_DIR/.$NAME.new.XXXXXX")
  $SUDO cp "$tmp/$asset" "$staged"
  $SUDO chmod 755 "$staged"
  $SUDO mv -f "$staged" "$target"
  if [ -n "$current" ]; then
    say "Upgraded $target: ${current#"$NAME "} -> $version"
  elif [ "$existed" -eq 1 ]; then
    say "Replaced $target (previous version unknown) with $version"
  else
    say "Installed $NAME $version to $target"
  fi

  restart_services
  case ":$PATH:" in
    *":$INSTALL_DIR:"*) ;;
    *) warn "$INSTALL_DIR is not on PATH" ;;
  esac
}

do_uninstall() {
  units=$(units_using_binary)
  if [ ! -e "$target" ] && [ -z "$units" ]; then
    say "$NAME is not installed at $target; nothing to do."
    return 0
  fi

  leftovers=""
  for unit_file in $units; do
    unit=$(basename "$unit_file")
    need_root_for "$UNIT_DIR"
    if systemctl is-active --quiet "$unit" || systemctl is-enabled --quiet "$unit" 2>/dev/null; then
      say "Stopping and disabling $unit ..."
      $SUDO systemctl disable --now "$unit" >/dev/null 2>&1 || warn "could not stop/disable $unit"
    fi
    # Collect config/data paths referenced by the unit for the summary.
    for f in $(sed -n 's/^EnvironmentFile=-\{0,1\}//p' "$unit_file"); do
      leftovers="$leftovers $f"
    done
    for d in $(sed -n 's/^StateDirectory=//p' "$unit_file"); do
      leftovers="$leftovers /var/lib/$d"
    done
    if [ "$PURGE" -eq 1 ]; then
      $SUDO rm -f "$unit_file"
      say "Removed $unit_file"
    else
      leftovers="$leftovers $unit_file"
    fi
  done
  if [ "$PURGE" -eq 1 ] && [ -n "$units" ]; then
    $SUDO systemctl daemon-reload
    for unit_file in $units; do
      $SUDO systemctl reset-failed "$(basename "$unit_file")" >/dev/null 2>&1 || true
    done
  fi

  if [ -e "$target" ]; then
    need_root_for "$INSTALL_DIR"
    $SUDO rm -f "$target"
    say "Removed $target"
  fi

  user_cache="${XDG_CACHE_HOME:-${HOME:-/nonexistent}/.cache}/gh-mini-mcp"
  [ -d "$user_cache" ] && leftovers="$leftovers $user_cache"
  if [ -n "$leftovers" ]; then
    say "Not deleted (remove manually if no longer needed):"
    for p in $leftovers; do
      [ -e "$p" ] && say "  $p"
    done
  fi
  say "$NAME uninstalled."
}

case "$COMMAND" in
  install|upgrade) do_install ;;
  uninstall) do_uninstall ;;
esac
