#!/bin/sh
# parley installer.
#   curl -fsSL https://raw.githubusercontent.com/quantumwake/parley/main/install.sh | sh
# Install and enroll this machine in one step, with an enrollment URL from your organization's admin:
#   curl -fsSL https://raw.githubusercontent.com/quantumwake/parley/main/install.sh | sh -s -- '<enrollment url>'
# (or PARLEY_ENROLL_URL='<enrollment url>'; the passphrase, if the URL has one, in STATEFS_ENROLL_PASSPHRASE)
# Enrolling sends nothing to statefs.ai; `parley config --statefs-ai URL` turns it on.
# See what the installer checks and where it writes (for debugging):
#   curl -fsSL https://raw.githubusercontent.com/quantumwake/parley/main/install.sh | sh -s -- --verbose
# Options (env): PARLEY_VERSION=v0.4.0  PARLEY_DIR=~/.local/bin  PARLEY_VERBOSE=1  NO_COLOR=1
set -e
REPO="quantumwake/parley"

# Arguments, in any order: --verbose (-v), --help (-h), and the enrollment URL.
VERBOSE=""
case "${PARLEY_VERBOSE:-}" in "" | 0 | false | no | off) ;; *) VERBOSE=1 ;; esac
ENROLL_URL=""
for arg in "$@"; do
  case "$arg" in
    -v | --verbose) VERBOSE=1 ;;
    -h | --help)
      echo "usage: install.sh [--verbose] ['<enrollment url>']"
      echo "  env: PARLEY_VERSION=v0.4.0  PARLEY_DIR=~/.local/bin  PARLEY_ENROLL_URL=...  PARLEY_VERBOSE=1  NO_COLOR=1"
      exit 0
      ;;
    --) ;;
    -*) echo "install.sh: unknown option $arg (try --help)" >&2; exit 2 ;;
    *) ENROLL_URL="$arg" ;;
  esac
done
[ -n "$ENROLL_URL" ] || ENROLL_URL="${PARLEY_ENROLL_URL:-}"

# Colour only on a terminal, and not with NO_COLOR (no-color.org) or TERM=dumb.
# Errors go to stderr, so stderr decides their colour.
colour_on() { [ -t "$1" ] && [ -z "${NO_COLOR:-}" ] && [ "${TERM:-}" != dumb ]; }
ESC="$(printf '\033')"
if colour_on 1; then
  BOLD="$ESC[1m"; DIM="$ESC[2m"; GREEN="$ESC[32;1m"; AMBER="$ESC[33;1m"; CYAN="$ESC[36m"; RESET="$ESC[0m"
else
  BOLD=""; DIM=""; GREEN=""; AMBER=""; CYAN=""; RESET=""
fi
if colour_on 2; then ERED="$ESC[31;1m"; EBOLD="$ESC[1m"; ERESET="$ESC[0m"; else ERED=""; EBOLD=""; ERESET=""; fi

# tilde shows a path in the home directory as ~/...
tilde() { case "$1" in "$HOME"/*) printf '~%s' "${1#"$HOME"}" ;; *) printf '%s' "$1" ;; esac; }
ok() { printf '  %s✓%s %s\n' "$GREEN" "$RESET" "$*"; }
warn() { printf '  %s!%s %s\n' "$AMBER" "$RESET" "$*"; }
debug() { [ -z "$VERBOSE" ] || printf '      %s%s%s\n' "$DIM" "$*" "$RESET"; }
# die <what failed> [detail lines...]: a red cross on stderr, then exit 1.
die() {
  printf '  %s✗%s %s%s%s\n' "$ERED" "$ERESET" "$EBOLD" "$1" "$ERESET" >&2
  shift
  for line in "$@"; do printf '    %s\n' "$line" >&2; done
  exit 1
}

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"; ARCH="$(uname -m)"
MACHINE="$OS $ARCH"
case "$ARCH" in x86_64|amd64) ARCH=amd64 ;; aarch64|arm64) ARCH=arm64 ;; *) die "no parley build for this architecture: $ARCH" "parley is built for amd64 and arm64" ;; esac
case "$OS" in darwin|linux) ;; *) die "this installer is for macOS and Linux" "on Windows, use install.ps1" ;; esac
ASSET="parley_${OS}_${ARCH}"
DIR="${PARLEY_DIR:-$HOME/.local/bin}"; mkdir -p "$DIR" "$HOME/.statefs-ai/bin"
TMP="$(mktemp)"; SUMS="$(mktemp)"
trap 'rm -f "$TMP" "$SUMS"' EXIT

printf '\n%sparley installer%s\n' "$BOLD" "$RESET"
debug "machine: $MACHINE -> asset $ASSET"
debug "install dir: $(tilde "$DIR")  (PARLEY_DIR)"

if [ -z "${PARLEY_VERSION:-}" ]; then
  # Pin the tag first, so the binary and SHA256SUMS come from one release.
  debug "latest release: https://github.com/$REPO/releases/latest"
  PARLEY_VERSION="$(basename "$(curl -fsSI "https://github.com/$REPO/releases/latest" | tr -d '\r' | awk -F/ '/^[Ll]ocation:/{print $NF; exit}')")"
  case "$PARLEY_VERSION" in v*) ;; *) die "could not find the latest parley release" "check the network, or set PARLEY_VERSION to a tag of github.com/$REPO" ;; esac
  ok "Latest release: ${BOLD}$PARLEY_VERSION${RESET}"
else
  ok "Release: ${BOLD}$PARLEY_VERSION${RESET} (from PARLEY_VERSION)"
fi
BASE="https://github.com/$REPO/releases/download/$PARLEY_VERSION"
debug "release URL: $BASE"
curl -fsSL "$BASE/$ASSET" -o "$TMP" || die "could not download $ASSET $PARLEY_VERSION" "URL: $BASE/$ASSET"
curl -fsSL "$BASE/SHA256SUMS" -o "$SUMS" || die "could not download the release's SHA256SUMS" "URL: $BASE/SHA256SUMS"
# Fail closed: no entry for this asset, or a different hash, installs nothing.
WANT="$(awk -v a="$ASSET" '$2 == a || $2 == "*" a {print $1; exit}' "$SUMS")"
if command -v sha256sum >/dev/null 2>&1; then GOT="$(sha256sum "$TMP" | awk '{print $1}')"; else GOT="$(shasum -a 256 "$TMP" | awk '{print $1}')"; fi
debug "sha256 want: ${WANT:-(no entry for $ASSET in SHA256SUMS)}"
debug "sha256 got:  $GOT"
if [ -z "$WANT" ] || [ "$GOT" != "$WANT" ]; then
  die "$ASSET $PARLEY_VERSION does not match the release's SHA256SUMS; nothing installed" \
    "want: ${WANT:-(no entry for $ASSET)}" "got:  $GOT"
fi
ok "Downloaded $ASSET, checksum matches"
chmod +x "$TMP"; mv "$TMP" "$HOME/.statefs-ai/bin/parley"; ln -sf "$HOME/.statefs-ai/bin/parley" "$DIR/parley"
debug "binary: $(tilde "$HOME/.statefs-ai/bin/parley")"
debug "link:   $(tilde "$DIR/parley") -> $(tilde "$HOME/.statefs-ai/bin/parley")"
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
  debug "copy for the Claude Code plugin: $(tilde "$PLUGIN_BIN/parley")"
fi
ok "Installed parley $PARLEY_VERSION -> $(tilde "$DIR/parley")"
PARLEY="parley"
case ":$PATH:" in
  *":$DIR:"*) ;;
  *)
    PARLEY="$(tilde "$DIR/parley")"
    warn "$(tilde "$DIR") is not on your PATH. Add this line to your shell profile:"
    printf '      %sexport PATH="%s:$PATH"%s\n' "$CYAN" "$DIR" "$RESET"
    ;;
esac

echo
if [ -n "$VERBOSE" ]; then "$DIR/parley" setup auto --verbose; else "$DIR/parley" setup auto; fi

if [ -n "$ENROLL_URL" ]; then
  printf '\n%sEnrollment%s\n' "$BOLD" "$RESET"
  "$DIR/parley" enroll "$ENROLL_URL"
  ok "Enrolled: new agent sessions on this machine are recorded"
fi

printf '\n%sNext%s\n' "$BOLD" "$RESET"
if [ -z "$ENROLL_URL" ]; then
  printf '  %s%s setup%s  %schoose which statefs, how to sign in, and which agent sessions parley records%s\n' "$BOLD" "$PARLEY" "$RESET" "$DIM" "$RESET"
fi
printf '  Restart the agent sessions that are open, so that they load parley.\n'
printf '\n%sOnce signed in, parley records every agent session on this machine, unless you choose otherwise in parley setup.%s\n' "$DIM" "$RESET"
