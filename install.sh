#!/bin/sh
# parley installer.
#   curl -fsSL https://raw.githubusercontent.com/quantumwake/parley/main/install.sh | sh
# Install and enroll this machine in one step, with an enrollment URL from your organization's admin:
#   curl -fsSL https://raw.githubusercontent.com/quantumwake/parley/main/install.sh | sh -s -- '<enrollment url>'
# (or PARLEY_ENROLL_URL='<enrollment url>'; the passphrase, if the URL has one, in STATEFS_ENROLL_PASSPHRASE)
# Enrolling sends nothing to statefs.ai; `parley config --statefs-ai URL` turns it on.
# Options (env): PARLEY_VERSION=v0.4.0  PARLEY_DIR=~/.local/bin
set -e
REPO="quantumwake/parley"
ENROLL_URL="${1:-${PARLEY_ENROLL_URL:-}}"
OS="$(uname -s | tr '[:upper:]' '[:lower:]')"; ARCH="$(uname -m)"
case "$ARCH" in x86_64|amd64) ARCH=amd64 ;; aarch64|arm64) ARCH=arm64 ;; *) echo "unsupported arch $ARCH" >&2; exit 1 ;; esac
case "$OS" in darwin|linux) ;; *) echo "use install.ps1 on Windows" >&2; exit 1 ;; esac
ASSET="parley_${OS}_${ARCH}"
DIR="${PARLEY_DIR:-$HOME/.local/bin}"; mkdir -p "$DIR" "$HOME/.statefs-ai/bin"
TMP="$(mktemp)"; SUMS="$(mktemp)"
trap 'rm -f "$TMP" "$SUMS"' EXIT
if [ -z "${PARLEY_VERSION:-}" ]; then
  # Pin the tag first, so the binary and SHA256SUMS come from one release.
  PARLEY_VERSION="$(basename "$(curl -fsSI "https://github.com/$REPO/releases/latest" | tr -d '\r' | awk -F/ '/^[Ll]ocation:/{print $NF; exit}')")"
  case "$PARLEY_VERSION" in v*) ;; *) echo "could not find the latest parley release" >&2; exit 1 ;; esac
fi
BASE="https://github.com/$REPO/releases/download/$PARLEY_VERSION"
curl -fsSL "$BASE/$ASSET" -o "$TMP"
curl -fsSL "$BASE/SHA256SUMS" -o "$SUMS"
# Fail closed: no entry for this asset, or a different hash, installs nothing.
WANT="$(awk -v a="$ASSET" '$2 == a || $2 == "*" a {print $1; exit}' "$SUMS")"
if command -v sha256sum >/dev/null 2>&1; then GOT="$(sha256sum "$TMP" | awk '{print $1}')"; else GOT="$(shasum -a 256 "$TMP" | awk '{print $1}')"; fi
if [ -z "$WANT" ] || [ "$GOT" != "$WANT" ]; then
  echo "$ASSET $PARLEY_VERSION does not match the release's SHA256SUMS; nothing installed" >&2
  exit 1
fi
chmod +x "$TMP"; mv "$TMP" "$HOME/.statefs-ai/bin/parley"; ln -sf "$HOME/.statefs-ai/bin/parley" "$DIR/parley"
# Claude Code's launcher execs ~/.claude/plugins/data/parley-parley/bin/parley
# and may relink ~/.statefs-ai/bin onto it. Copy so PATH and hooks match.
# A running parley (a daemon or a wait) runs that file, and Linux refuses to
# write over a running binary (ETXTBSY), so copy beside it and rename over it: a rename
# replaces the name and leaves the running process its old file.
if [ -d "$HOME/.claude/plugins/data/parley-parley" ]; then
  PLUGIN_BIN="$HOME/.claude/plugins/data/parley-parley/bin"
  mkdir -p "$PLUGIN_BIN"
  cp "$HOME/.statefs-ai/bin/parley" "$PLUGIN_BIN/parley.new.$$"
  chmod +x "$PLUGIN_BIN/parley.new.$$"
  mv -f "$PLUGIN_BIN/parley.new.$$" "$PLUGIN_BIN/parley"
fi
echo "installed parley $PARLEY_VERSION -> $DIR/parley"
case ":$PATH:" in *":$DIR:"*) ;; *) echo "note: $DIR is not on your PATH; add:  export PATH=\"$DIR:\$PATH\"" ;; esac
"$DIR/parley" setup auto
if [ -n "$ENROLL_URL" ]; then
  echo "enrolling this machine..."
  "$DIR/parley" enroll "$ENROLL_URL"
  echo "done: new agent sessions on this machine are recorded (restart any that are open)"
else
  echo "next: sign in to statefs.io:  parley profile create statefs-io --auth oidc --use && parley login"
  echo "      (or, with an enrollment URL from your organization's admin: parley enroll '<enrollment url>')"
fi
echo "parley records every agent session on this machine. To record only chosen projects: parley scope off, then parley enable --project in each project"
