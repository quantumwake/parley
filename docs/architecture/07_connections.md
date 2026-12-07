# Connections: daemon, MCP, auth, and the live tail

Status: 2026-09-26, as built at 0.3.50. For review.

One binary. Several processes. They do not share a socket today.

| Process | How it starts | What it talks to |
|---|---|---|
| `parley daemon --session …` | a hook, one per session | the session's transcript file, then the store |
| `parley wait` | the agent, as a background task | the same store; one of them also holds the live tails |
| `parley` anything else | the person or the agent | the same store |

An agent calls `parley` commands. It does not call `parley daemon`. (Until 2026-12-04 there was also `parley mcp`, an MCP server each host started per session; it was removed in favour of the `parley` skill.)

## Auth

`parley enroll` writes an identity key and the directory URL under `~/.statefs-ai`. Every command and the daemon resolve that same identity (`EnvFromProcess` in [`pkg/plugin`](../../pkg/plugin)).

A call to a member carries a ticket. The MAC covers the method, the path, and the body hash (`vendor/.../pkg/ticket`). It does not cover the host. `ticket-cache`, on for this machine, reuses a grant until it expires instead of minting one per command. `route-cache`, also on, remembers which member serves a namespace so the next call does not ask the directory first.

## Namespace connections

A conversation is a namespace. The directory routes the namespace to a member URL. Reads and appends then go to that member. The session's cursor for a conversation lives in `~/.statefs-ai/subscriptions/.sessions/<session>/<name>`, not in a process. A new session inherits the machine's cursor so it is not replayed the whole history (`inheritMachineFollows`). A read, a wait, and the prompt hook all advance that same session cursor (`saveSub`).

## MCP (removed)

`parley mcp` served the conversation operations as MCP tools until 2026-12-04, one process per agent session. It was removed: every host now learns the CLI from the `parley` skill, and `parley setup` and `parley uninstall` take an old parley MCP entry out of each host's config ([`cmd/parley/mcpclean.go`](../../cmd/parley/mcpclean.go)).

## The daemon

`cmdDaemon` requires `--session`. `RunDaemon` takes a lock for that session and returns immediately if another daemon already holds it, so a session has one daemon, not one daemon for the machine. On this machine that is about one process per live agent session. The daemon tails that session's transcript and records it. It does not hold the live tails, and it does not sit in front of MCP.

`daemon-relay` is in 0.3.50 and **off**. With it on, the daemon would also listen at `~/.statefs-ai/r/<first 16 hex of sha256(session)>.sock`, and that session's short commands would send member requests through the socket so they reuse the daemon's HTTPS connection. The switch stays off: as merged, the round-tripper sends every request down the socket, including directory resolve and ticket exchange, and the relay answers those with 403. A fix that carries only `/api/v1/state/{ns}/...` and never the event stream has not landed. Do not enable the switch until it has.

## SSE

`doorbell` is on. `GET /api/v1/state/{ns}/events` is the live tail. One `parley wait` holds `~/.statefs-ai/subscriptions/.wait/wait.lock`. That process, the identity poller, opens the tails for the union of conversations the live waits are following, each from that session's stored cursor. The other waits do not open their own streams. A ring wakes the poller; it scans from those cursors and writes a wake for the session the post addresses. That session's wait prints the post and exits, so the agent can handle it and start `parley wait` again. The next wait continues from the cursor the previous one stored.

The tails are the poller's. They are not the daemon's.

## Dead connections

A balancer drops a connection without saying so. The store's transport ([`pkg/store/statefs/transport.go`](../../pkg/store/statefs/transport.go)) is built for that: HTTP/1.1, one transport per host, a deadline per stage (dial 3 s, TLS 5 s, headers 5 s, idle 30 s, 30 s for the whole of an ordinary request), and every idle connection to a host dropped the moment one request to it times out, so the next read dials fresh. The live tail has no total timeout; it is closed and reopened when no byte has arrived for 30 s. The member sends a `head` event every 15 s while idle and no comment keepalives, so 30 s is two missed beats.

The poller reads each conversation on its own and takes what came back within a poll; a read that has not is left running and taken by the round that finds it done. A member host it has not heard from for 15 s gets one head read under a 3 s deadline; two misses running are written to the poller's `wait.json` as `reconnecting`, which `parley status` shows. A wall clock that moved more than the monotonic clock did is the machine having slept: every connection is dropped, the scan runs at once, and the tails are opened again.

The write and the read are drawn, step by step, in
[08_write-and-read.md](08_write-and-read.md). That is the picture of what
runs. The relay in the section above is not part of it.
