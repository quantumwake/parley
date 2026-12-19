#!/bin/sh
# parley-gate: the approval gate's hook for an agent CLI.
#
#   parley-gate <claude|codex|cursor|grok> [path of parley]   (hook JSON on stdin)
#
# It runs `parley gate check --hook <cli>`. The plugin can update before the
# parley binary does. A parley that has no `gate` command must not stop every
# command, and must not let a gated one run. So, when the parley it finds does
# not answer `parley gate check -- true` with an allow, this script refuses
# the gated forms by a fixed pattern, and lets every other command run.
#
# Exit 0 allows; exit 2 denies, with the reason on stderr. Claude Code, Codex,
# Cursor and Grok all read exit 2 as a deny.

host="${1:-claude}"
parley="${2:-$(dirname "$0")/parley}"
input="$(cat)"

if "$parley" gate check -- true 2>/dev/null | grep -q '"allow":true'; then
  printf '%s' "$input" | "$parley" gate check --hook "$host"
  exit $?
fi

allow() {
  [ "$host" = cursor ] && echo '{}'
  exit 0
}

# Only a tool call with a command can be a shell command.
case "$input" in
  *'"command"'*) ;;
  *) allow ;;
esac

w='(^|[^A-Za-z0-9_.-]|\\[nt])'   # the start of a word (a line break in JSON is \n)
e='([^A-Za-z0-9_.-]|$)'           # the end of a word
g="${w}git( +(-C|-c) +[^ \"]+| +--?[A-Za-z-]+(=[^ \"]*)?)* +"   # git and its own flags
gated="${w}gh +pr +merge${e}"
gated="$gated|${w}gh +release +(create|edit|delete)${e}"
gated="$gated|${w}gh +repo +delete${e}"
gated="$gated|${w}gh +workflow +run${e}"
gated="$gated|${w}gh +api[^\"]*(-X *|--method[ =]*)(DELETE|delete|PUT|put)${e}"
gated="$gated|${w}gh +api[^\"]*/merge${e}"
gated="$gated|${g}push[^\"]*[ :/+](main|master)${e}"
gated="$gated|${g}push[^\"]*(--tags|--follow-tags|--delete|--mirror|--all|--force|--force-with-lease| -d${e}| -f${e}| \+| :)"
gated="$gated|${g}tag${e}"
gated="$gated|${w}kubectl${e}|${w}helm${e}"

if printf '%s' "$input" | grep -Eq "$gated"; then
  reason="parley is older than the plugin: upgrade parley; gated commands are refused until then"
  case "$host" in
    cursor) printf '{"permission":"deny","user_message":"%s","agent_message":"%s"}\n' "$reason" "$reason" ;;
    *) printf '{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"%s"}}\n' "$reason" ;;
  esac
  echo "parley gate: $reason" >&2
  exit 2
fi

allow
