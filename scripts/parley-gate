#!/bin/sh
# parley-gate: the approval gate's hook for an agent CLI.
#
#   parley-gate <claude|codex|cursor|grok> [path of parley]   (hook JSON on stdin)
#
# It runs `parley gate check --hook <cli>`. A tool call with no shell
# command (a file edit, a search) passes at once.
#
# The plugin can update before the parley binary does, and a hook must
# answer in a few seconds. So this script never builds or downloads parley
# (PARLEY_NO_FETCH), and when the parley it finds does not answer
# `parley gate check -- true` with an allow (an old parley, or none), it
# decides by itself, strictly:
#   - it refuses a line that names gh, git, git-*, kubectl, helm, hub or github.com,
#     unless the line is one plain git command that reads or works locally;
#   - it refuses a line that can make a command name the gate cannot see:
#     $( ), backticks, $'…', a backslash, empty quotes in a word, eval, a
#     variable as a command, a zsh =name;
#   - it lets every other line run.
#
# Exit 0 allows; exit 2 denies, with the reason on stderr. Claude Code, Codex,
# Cursor and Grok all read exit 2 as a deny.

host="${1:-claude}"
parley="${2:-}"
input="$(cat)"

allow() {
  [ "$host" = cursor ] && echo '{}'
  exit 0
}

refuse() {
  reason="parley did not answer, so its hook refuses this ($1). This is no switch, and parley gates cannot change it. Repair parley: run parley version, then parley upgrade"
  case "$host" in
    cursor) printf '{"permission":"deny","user_message":"%s","agent_message":"%s"}\n' "$reason" "$reason" ;;
    *) printf '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"%s"}}\n' "$reason" ;;
  esac
  echo "parley gate: $reason" >&2
  exit 2
}

# Only a tool call with a command can be a shell command.
case "$input" in
  *'"command"'*) ;;
  *) allow ;;
esac

if [ -z "$parley" ]; then
  parley="$(dirname "$0")/parley"
  PARLEY_NO_FETCH=1
  export PARLEY_NO_FETCH
fi

if "$parley" gate check -- true 2>/dev/null | grep -q '"allow":true'; then
  printf '%s' "$input" | "$parley" gate check --hook "$host"
  exit $?
fi

w='(^|[^A-Za-z0-9_.-]|\\[nt])'   # the start of a word (a line break in JSON is \n)
e='([^A-Za-z0-9_.-]|$)'
tools="${w}(gh|git|kubectl|helm|hub)${e}|${w}git-[a-z]|github\.com"
safe_git='"command": *"git (status|log|diff|show|add|commit|fetch|branch|rev-parse|stash|checkout|switch)( [^"\;&|$`<>()]*)?"'
tricks='\$\(|`|\$'"'"'|\\\\|'"''"'|\\"\\"|(^|[;&|( ])=[A-Za-z]|(^|[^A-Za-z0-9_])eval( |$)|(^|[;&|(]|"command": *") *\$[A-Za-z_{]'

if printf '%s' "$input" | grep -Eq "$tricks"; then
  refuse "a line with \$( ), backticks, a backslash or eval"
fi

if printf '%s' "$input" | grep -Eq "$tools" && ! printf '%s' "$input" | grep -Eq "$safe_git"; then
  refuse "a line that names a gated tool"
fi

allow
