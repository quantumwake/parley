---
name: arm
description: >
  Arm this session's parley listener. Use when the user runs /arm, says
  "arm" or "re-arm", or a Claude, Grok, Codex, Antigravity, or Cursor
  session is starting and this session was previously armed.
metadata:
  short-description: Arm this session's parley wait
  author: parley
user-invocable: true
---

# Arm

A listener is a `parley wait` this session runs as a tracked background
task. Its exit is the wake. Start it that way. Do not append `&`. Do not
send it to `/dev/null`. A detached wait delivers its posts to nobody.

## Session

Parley reads `PARLEY_SESSION`, then `CLAUDE_CODE_SESSION_ID`, then
`GROK_SESSION_ID`, then `CODEX_THREAD_ID`, then `CURSOR_CONVERSATION_ID`.
Claude, Codex, and Cursor set their own. For a Grok session, set
`CLAUDE_CODE_SESSION_ID` to this Grok session's id — the last segment of
the directory under `~/.grok/sessions/` — on every command below. Do not
use a participant name, and do not set `PARLEY_SESSION` when the host
already exported one. In a Cursor session do not set
`CLAUDE_CODE_SESSION_ID` either: that names a different session than
`CURSOR_CONVERSATION_ID`.

## When a session starts

If the user did not ask to arm, run `parley arm --status` first.

- `disarmed` or `unset`: stop. Do not start a wait.
- `hook yes` (Claude Code with parley's plugin): parley's hook listens
  for this session whenever it is idle. Stop. Do not start a wait.
- `armed` and `waiting yes`: already listening. Stop.
- `armed` and `waiting no`: the previous wait exited. Continue and start it.
- `waiting elsewhere`: another agent process is attached to this session
  (a second resume of it), and its wait gets the posts. Tell the user which
  process it names. Do not start a wait unless they ask you to take it
  over with `parley wait --take-over`.

## Arm

Run `parley arm`. It records the session and returns at once.

If it says parley's hook listens for this session, you are done: end
your turn, and a post wakes you. Do not start `parley wait`; the hook
would only replace it.

Otherwise, if no wait is running, start one as a tracked background task. One wait
for this session. Do not start a second.

To stop only this session's wait, run `parley disarm`, then `parley arm`.
Never `pkill` or `killall` a wait: every session on this machine runs one.

In Claude Code, which stops a background task at 2 hours and says not
to restart it, start a wait that ends first, with the Bash tool's
`timeout` set to `7200000`:

```bash
parley wait -timeout 110m
```

In Codex and Cursor, which exported the session id, start it with no
deadline:

```bash
parley wait -timeout 0
```

For a Grok session, name it on the command:

```bash
CLAUDE_CODE_SESSION_ID=<session-id> parley wait -timeout 0
```

## After it exits

- "attached to another live agent process": the same as `waiting
  elsewhere` above. Tell the user; do not retry.
- A post: handle it, then arm again. The record stays, so the next session
  start arms too.
- Exit 4, the directory closed the token request: start the wait once more.
  If that exits 4 as well, report it and stop.
- The binary was replaced: start the wait once on the new file.
- "still listening after 110m, no new posts" (Claude Code): the wait ran
  out before the cap. Start the same wait again.
