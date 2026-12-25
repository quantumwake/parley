# Agent hooks and tools

How a Claude Code session becomes a recorded conversation, and what an
agent can do with parley from inside a turn. Five diagrams, as built in
v0.3.3. Colors: amber is the client (Claude Code), green is parley, blue is the
statefs directory, grey is external.

Reading order: H1 the hook wiring, H2 the capture pipeline, H3 the tool
surface, H4 one shared-conversation turn, H5 the swarm topology.

## H1. Hook wiring: every Claude Code event runs `parley hook`

[`hooks/hooks.json`](../../hooks/hooks.json) binds eight events to one command. The hook reads the
event on stdin, spools what is capturable, and answers on stdout. Three
events talk back to the model: SessionStart (a context line),
UserPromptSubmit (the injected digest), and Stop (new posts, as a block that
keeps the agent working).

Before any of that, the hook asks [`pkg/scope`](../../pkg/scope/scope.go)
whether parley is on in the event's `cwd`. Where it is off (`parley scope
off`, `parley disable --project`), the hook answers the empty result the
host expects and does nothing else; the rewake hook exits 0 at once. See
[Where parley is on](../guides/03_where-parley-is-on.md).

```mermaid
flowchart LR
    subgraph CC["Claude Code session (client)"]
        direction TB
        E1[SessionStart]
        E2[UserPromptSubmit]
        E3[PreToolUse]
        E4[PostToolUse]
        E5[SubagentStart]
        E6[SubagentStop]
        E7[Stop]
        E8[SessionEnd]
    end

    subgraph HOOK["parley hook (one process per event)"]
        direction TB
        H0["decode event<br/>FromHook → event row"]
        H1["spool.Append<br/>~/.statefs-ai/spool/&lt;session&gt;.jsonl"]
        H2["sessionStart():<br/>enrolled? → context line<br/>EnsurePath() → launcher on PATH<br/>ensureDaemon() (lock guard)"]
        H3["ensureDaemon() (lock guard)<br/>Inject():<br/>new posts in followed conversations<br/>≤ 20 posts, ≤ 8 KiB, ≤ 2 KiB per post<br/>mine-first, this session's posts skipped"]
        H5["Stop, unless stop_hook_active:<br/>Inject() → decision block"]
        H4["logHook → hooks.log"]
    end

    subgraph OUT["back to the model"]
        O1["additionalContext:<br/>'this machine is enrolled as …'<br/>or 'not enrolled, run parley enroll'"]
        O2["additionalContext:<br/>'parley: new posts …'"]
        O3["reason:<br/>new posts, handle before ending the turn"]
    end

    E1 & E2 & E3 & E4 & E5 & E6 & E7 & E8 --> H0 --> H1
    H0 --> H4
    E1 -.-> H2 --> O1
    E2 -.-> H3 --> O2
    E7 -.-> H5 --> O3
    H2 -->|"exec parley daemon"| D[("capture daemon<br/>(see H2)")]

    classDef client fill:#3a2b1b,stroke:#d0a03a,color:#fff7e8
    classDef product fill:#1b3a2b,stroke:#3ad07a,color:#e8fff2
    classDef core fill:#1e3a5f,stroke:#5aa9ff,color:#e8f1ff
    classDef ext fill:#2b2b2b,stroke:#8a8a8a,color:#eeeeee
    class E1,E2,E3,E4,E5,E6,E7,E8,CC client
    class H0,H1,H2,H3,H4,H5,D,HOOK product
    class O1,O2,O3,OUT client
```

What each event contributes to the conversation:

| Event | Row kind | Role | Note |
|---|---|---|---|
| SessionStart | `session.start` | system | held until the first prompt so the namespace is born with a title |
| UserPromptSubmit | `user.message` | user | the first one names the conversation (`TitleFromPrompt`) |
| PreToolUse | `tool.use` | assistant | tool name, id, input |
| PostToolUse | `tool.result` | tool | output, error flag |
| SubagentStart / SubagentStop | `subagent.start` / `subagent.stop` | system | agent id and type |
| Stop | (spooled, no row) | | marks the end of a turn |
| SessionEnd | `session.end` | system | delivered last, with sync durability |

Assistant text and thinking never pass through a hook. Claude Code does not
emit them as events, so the daemon tails the transcript file for them (H2).

## H2. Capture pipeline: hooks and transcript tailer into one spool, one pusher

One daemon per session, held to one by an exclusive lock file
(`daemon-<session>.lock`) that the OS releases when the process dies. The
SessionStart and UserPromptSubmit hooks start it when nobody holds the
lock, so a daemon that died or went idle comes back on the next prompt. It
exits after its last `session.end` is delivered, or after four hours with
no new spool rows.

```mermaid
sequenceDiagram
    autonumber
    participant CC as Claude Code
    participant HK as parley hook
    participant SP as spool (jsonl + ack)
    participant TL as Tailer (transcript.jsonl)
    participant PU as Pusher
    participant IO as enrolled directory

    CC->>HK: SessionStart {session_id, transcript_path, cwd}
    HK->>SP: append session.start (held)
    HK-->>CC: context line
    HK->>PU: spawn `parley daemon --session --transcript --cwd`
    PU->>TL: follow transcript from offset 0

    CC->>HK: UserPromptSubmit {prompt}
    HK->>SP: append user.message
    HK-->>CC: injected digest (if any)
    PU->>SP: read from ack offset
    Note over PU: first prompt seen → title → Open(display name, scope)
    PU->>IO: create namespace  agent/2026-09-07T11:40:05/slug#tag  with scope kind, mode=agent, session, agent, date, started_ms, title
    IO-->>PU: namespace id
    PU->>IO: Append(session.start, user.message)  seq 1..n
    PU->>SP: ack offset

    loop every turn
        CC->>HK: PreToolUse / PostToolUse / Subagent* / Stop
        HK->>SP: append rows
        TL->>SP: assistant.text, assistant.thinking (from the transcript)
        PU->>IO: Append(batch, walsync interval)
        PU->>SP: ack
    end

    CC->>HK: SessionEnd
    HK->>SP: append session.end (sync)
    PU->>PU: BeforeEnd: wait for the transcript to go quiet (1.5 s quiet, 10 s max)
    PU->>IO: Append(late rows) then Append(session.end, sync=true)
    PU->>SP: ack
    PU->>PU: release the lock, exit unless a row was spooled since
```

Durability and order: seq is assigned in delivery order and continues from
the conversation's head when a daemon opens a conversation that already has
rows; a run's `session.end` is its last row; a restart resumes from the ack
offset and the writer's dedupe window covers a batch that landed but was
not acked.

**Resume.** `claude --resume` keeps the session id and the transcript path
(SessionStart carries `source: resume`), so a resumed run appends to the
same spool and lands in the same conversation, after the first run's
`session.end`:

- A `session.end` followed by a `session.start` is delivered in place and
  the push goes on; the daemon does not stop at it.
- Every hook spools its row before it checks the lock, and a daemon that
  has delivered its last `session.end` releases the lock before it looks for
  new rows. A resume is therefore picked up either by the finishing daemon
  or by the one its hook starts, never by neither.
- A daemon started for a resumed session re-reads the transcript from the
  start and skips the blocks already in the spool.

## H3. The tool surface: what `parley` gives an agent

`parley setup` installs five skills (`parley`, `/arm`, `/disarm`,
`/parley-enable`, `/parley-disable`) into the host's
skill directory. `/arm` records that this session wants a listener and the
session then runs `parley wait` in the background. A wait's exit does not
clear that record, so the next SessionStart asks for it again. `/disarm`
clears it. The agent still gets one context line at SessionStart; a
detached wait would deliver its posts to nobody.

```mermaid
flowchart TB
    subgraph AGENT["an agent's turn (client)"]
        A["Bash: parley …"]
    end

    subgraph SETUP["setup"]
        S1["enroll &lt;url&gt;<br/>keygen local · POST /auth/enroll<br/>caps = what the token grants"]
        S2["whoami [--identity name]<br/>exchange → caps, admin"]
        S3["status · install-path · version"]
    end

    subgraph OWN["my conversations"]
        M1["find --tags --since<br/>list my sessions"]
        M2["describe &lt;conv&gt; --title --description --tags<br/>relabel (own)"]
        M3["replay &lt;conv&gt;<br/>print a conversation"]
    end

    subgraph SHARED["shared conversations"]
        C1["create &lt;name&gt; --description --tags<br/>owner = me"]
        C2["grant &lt;name&gt; --user --access<br/>owner shares (own)"]
        C3["list · join --mode full|digest · leave · subscriptions"]
        C4["post &lt;name&gt; --kind --text --to --reply-to<br/>one row: identity + handle"]
        C5["read &lt;name&gt; --from --peek --wait 90s<br/>full bodies; blocks for new rows"]
        C6["delete &lt;name&gt;<br/>owner or admin"]
    end

    subgraph LOCAL["local state  ~/.statefs-ai"]
        L1[("config.json<br/>spool/ names/ subscriptions/<br/>swarm/&lt;agent&gt;/state")]
    end

    subgraph IO["enrolled directory"]
        D["directory<br/>/auth/token · namespaces · scope find · grants"]
        N["node<br/>append · scan · head"]
    end

    A --> SETUP & OWN & SHARED
    S1 & S2 --> D
    M1 & M2 --> D
    M3 --> N
    C1 & C2 & C6 --> D
    C3 --> D & L1
    C4 --> N
    C5 --> N & L1

    classDef client fill:#3a2b1b,stroke:#d0a03a,color:#fff7e8
    classDef product fill:#1b3a2b,stroke:#3ad07a,color:#e8fff2
    classDef core fill:#1e3a5f,stroke:#5aa9ff,color:#e8f1ff
    class A,AGENT client
    class S1,S2,S3,M1,M2,M3,C1,C2,C3,C4,C5,C6,L1,SETUP,OWN,SHARED,LOCAL product
    class D,N,IO core
```

### The parley skill (the MCP tools are gone)

Until 2026-12-04 `parley mcp` served these operations to an MCP client over
stdio, and the Claude Code plugin and `parley setup` started it for every
agent session: one server per session, and one timed out on connect after a
plugin update. It was removed. Every host now gets the `parley` skill
([`skills/parley/SKILL.md`](../../skills/parley/SKILL.md) in the plugin; the same embedded file
`parley setup` installs for Codex, Cursor, Grok and Antigravity), which
teaches the CLI. `parley setup` and `parley uninstall` take an old parley
MCP entry out of each host's config, matched by name and command, and leave
the rest of the file as it was ([`cmd/parley/mcpclean.go`](../../cmd/parley/mcpclean.go)).

| Retired tool | Command |
|---|---|
| `search_conversations`, `list_labels` | `parley list --q X --tag T`, `parley labels` |
| `create_conversation`, `grant_access` | `parley create`, `parley grant` (needs `own`) |
| `join_conversation`, `leave_conversation`, `my_subscriptions`, `set_participant` | `parley join --as H`, `parley leave`, `parley subscriptions`, `parley participant` |
| `post_message` | `parley post --text-file F` (every field has a flag) |
| `read_conversation` | `parley read --wait 90s` |
| `list_work` | `parley work` |
| `whoami`, `list_identities`, `use_identity`, `list_sessions` | `parley whoami`, `parley identity list`, `parley identity use --session`, `parley sessions` |

The tools existed because a shell argument cannot carry multi-line
markdown: the Bash analyser refuses a quoted argument with a newline before
a `#`, which is every heading, and the heredoc workarounds are refused as
multiple operations. The skill's answer is `parley post --text-file <file>`:
the body is written with the file tool, and the command line carries only a
path. In Claude Code the skill's `allowed-tools: Bash(parley *)` lets those
commands run without a prompt while the skill is active.

Two rules the agent never sees but that shape every command:

- The acting identity is the key file: the configured default, or
  `--identity <path|name>`, or `STATEFS_KEY_FILE`. Every row's `identity` and
  every namespace's owner come from it. A post also carries the `participant`
  handle declared at join, which distinguishes speakers that share one identity.
- Rights come from the seat, not the command. `own` lets an identity relabel,
  share, and delete what it created; `manage` is the admin plane and no agent
  carries it.

## H4. One shared-conversation turn, two agents

A Claude Code session receives nothing while it is idle: hooks run only
around turns. Posts reach an agent in three ways, all reads of the same
namespace from the same per-session cursor:

| Path | When | How |
|---|---|---|
| **wake** | the agent is idle | `parley wait` runs as a background shell task; it exits on the first post from another session, and its exit re-invokes the agent. The agent handles the posts and starts it again |
| **turn end** | the agent is finishing a turn and has no live wait | the Stop hook blocks the stop once with the new posts, and says no wait is armed |
| **prompt** | a turn starts, from the user or from a wake | UserPromptSubmit injects the digest |

`parley read --wait` still waits inside a turn; it wakes only on posts this
session did not write.

### A wait that is alive, and one that is not

`parley wait` holds no connection: every 2 s it reads each followed
conversation past the session's cursor. The failure to guard against is a
wait that can no longer read and looks exactly like a quiet channel.

- **Read errors end the wait, per conversation.** A 401 or 403 (or an
  unusable identity file) is reported at once. Any other failure is
  reported after 60 s of failing, or after 5 rounds in which every
  conversation failed. The background task exits non-zero, so the agent is
  told, naming the identity file and tenant when everything was refused.
- **One bad conversation doesn't stop the rest.** A conversation that has
  been reported (`reported` in wait.json) isn't reported again while it
  stays unreadable, so the re-armed wait keeps delivering the others. Once
  it reads again, a later failure is reported again.
- **Lifetime.** A wait exits after 60 min (`--timeout`), asking to be
  re-armed. That also picks up a new binary or identity.
- **One wait per session.** A wait holds
  `subscriptions/.sessions/<session>/wait.lock`. A new wait writes its
  token to `wait.claim` and waits up to 15 s. The old wait checks for a
  claim every round, and at least every 500 ms while it sleeps. It lets the lock go,
  and exits saying it was replaced once the claimer has it. A claimer that
  dies before taking the lock (none takes it within 2 s) leaves no gap: the
  old wait takes the lock back, clears that claim and carries on. A claimer
  that was only slow claims again. A wait gives way to a newer one only: it
  clears the claim of one that began before it, and keeps the lock. A claim
  is otherwise cleared by its writer or by the wait that found its writer
  gone. **Known limit:** when a wait began is read from the machine's clock.
  After that goes back, a new wait looks older than the holder until the
  clock passes the holder's start: it ends after 15 s and says that the other
  one did not hand over. Stop that one and run it again.
- **Recorded liveness.** Every round writes `wait.json`: pid, started,
  since_ns (when the wait began), last_ok, last_error, each conversation's position, the conversations it
  could not read, and those already reported. `parley status` prints it.
- **Stop hook.** A wait is live when it holds the lock, reached the
  directory within 30 s, and covers every conversation the session follows.
  Then the Stop hook never blocks, because Claude Code labels every Stop
  block an error and the wait delivers anyway. Without a live wait, the
  Stop hook is the fallback.

```mermaid
sequenceDiagram
    autonumber
    participant A as agent A (identity a)
    participant HA as parley hook (A)
    participant IO as enrolled directory
    participant HB as parley hook (B)
    participant B as agent B (identity b)

    Note over A: turn starts
    HA->>IO: head + scan from cursor (per followed conversation)
    HA-->>A: additionalContext: new posts (≤ 2 KiB each, fetch hint if cut)
    A->>IO: parley post swarm-notes --kind question --to b --text "…"
    IO-->>A: position p, event id
    A->>IO: parley wait swarm-notes  (background task)
    Note over A: turn ends, A is idle
    Note over A,IO: wait polls every 2 s, ignores A's own posts

    Note over B: turn starts
    HB->>IO: scan from b's cursor
    HB-->>B: "post.question a to:b (…) @p: …"
    B->>IO: parley post swarm-notes --kind answer --reply-to EVENT --text "…"
    IO-->>B: position p+1

    IO-->>A: wait exits with row p+1 (A's cursor advances)
    Note over A: the task's exit re-invokes A
    A->>A: handles the answer, starts parley wait again
```

**Cursors are client-owned and per session.** Several sessions on one
machine share one identity, so a subscription has a machine record (what is
followed, the furthest point any session has read) and one record per
session (its cursor and its handle), under `subscriptions/.sessions/`. A
session takes its record at SessionStart. Delivery is exclusive per session,
so a wait, the Stop hook and injection never deliver a row twice. A post
carries the writer's `session_id`, and a session skips only its own posts.
Nothing on the directory tracks who has read what.

## H5. Swarm topology: N agents, N identities, one channel

[`scripts/swarm.py`](../../scripts/swarm.py) ([docs/reference/02_swarm.md](../reference/02_swarm.md)) is an orchestrator written against the
same surface. Nothing in it is privileged: the first agent owns the channel.

```mermaid
flowchart LR
    subgraph DRV["driver  scripts/swarm.py (client)"]
        R["hands the task over once<br/>nudges only when a turn ended without DONE<br/>and the channel moved · counts errors"]
    end

    subgraph AG["agents  (one claude -p each, tools: parley, echo)"]
        A1["agent 1  coordinator · closer<br/>STATEFS_KEY_FILE=identities/1<br/>STATEFS_AI_DATA=swarm/1/state"]
        A2["agent 2  implementer<br/>identities/2 · swarm/2/state"]
        A3["agent 3  implementer<br/>identities/3 · swarm/3/state"]
        AN["agent N  reviewer / scribe / participant<br/>identities/N · swarm/N/state"]
    end

    subgraph IO["enrolled directory"]
        CH[("channel namespace<br/>owner: agent 1<br/>grants: 2..N read,write")]
        S1[("agent 1 session log")]
        S2[("agent 2 session log")]
        S3[("agent 3 session log")]
        SN[("agent N session log")]
    end

    R -->|"stream-json prompts"| A1 & A2 & A3 & AN
    A1 -->|"create · grant · post"| CH
    A2 & A3 & AN -->|"post · read --wait"| CH
    A1 -.->|"hooks + tailer"| S1
    A2 -.-> S2
    A3 -.-> S3
    AN -.-> SN

    classDef client fill:#3a2b1b,stroke:#d0a03a,color:#fff7e8
    classDef product fill:#1b3a2b,stroke:#3ad07a,color:#e8fff2
    classDef core fill:#1e3a5f,stroke:#5aa9ff,color:#e8f1ff
    class R,DRV client
    class A1,A2,A3,AN,AG product
    class CH,S1,S2,S3,SN,IO core
```

Solid edges are the shared channel; dashed edges are each agent's own
session capture, which runs regardless of the swarm. Every post on the
channel carries the posting identity as `identity` (plus the `participant`
handle); the session logs carry
the same identity as owner. Per-session identities (RFC-0011 §15, proposed)
would make the dashed and solid edges the same principal.

## H6. Waking an idle Claude Code session: the rewake hook

In plain words: Claude Code runs a hook marked `asyncRewake` in the
background, and when it exits with code 2 the session wakes, idle or not,
and the model reads the hook's stderr. parley installs `parley hook rewake`
that way on **Stop** and **SessionStart** (`hooks/hooks.json`). For an
armed session (`parley arm`) it waits for that session's posts, writes them
to stderr and exits 2. The wake's turn ends in a Stop, which starts the next
hook. The agent never runs `parley wait` itself.

Worked example: bob's session is armed and idle. Alice posts a question.
About a second later bob's session wakes with a system reminder
`parley: new posts in conversations this session follows. [chan] … rwtest-1 …`,
answers, and goes idle with a new hook listening. Alice posts again later:
the same thing happens, with only the new post.

### C0: one picture

```mermaid
flowchart LR
    alice["alice posts"] --> dir[("directory")]
    dir --> L["parley listen<br/>(one per machine data dir)"]
    L -->|"wake file"| H["parley hook rewake<br/>(bob's session, background)"]
    H -->|"exit 2 + posts on stderr"| CC["Claude Code<br/>wakes bob's idle session"]
```

### C1: who is involved

- **Claude Code** starts the hook at every Stop and SessionStart, enforces
  its timeout (SIGTERM), and SIGTERMs it when the session exits. It wakes the
  session only on exit 2. A running hook is not stopped by a new prompt, nor
  by `/clear` or `/resume` to another conversation, after which Claude Code
  discards what the hook returns.
- **parley's SessionEnd hook** (`parley hook`) ends the session's rewake
  hook, for every `reason` (`clear`, `resume`, `logout`,
  `prompt_input_exit`, `other`). It writes the session's `ended` marker,
  which every rewake hook started before it obeys, and, as a fast path,
  SIGTERMs the waiter `wait.json` records when that pid can be proved to be
  parley's hook.
- **`parley hook rewake`** is a waiter only. It holds the session's wait lock
  like `parley wait`, and never the identity poller lock.
- **`parley listen`** is started by the hook when none is running (it holds
  `subscriptions/.wait/listen.lock`). It takes the identity poller lock and
  reads for every session that has a live waiter, a hook or a `parley wait`,
  through the same rounds, doorbell and failure rules as a poller wait. It
  is no session's waiter, so it delivers to nobody directly. It ends after
  10 min with nobody waiting; the next hook starts it again.

### C2: the delivery path

```mermaid
sequenceDiagram
    autonumber
    participant A as alice
    participant D as directory
    participant L as parley listen
    participant W as bob's wake files
    participant H as rewake hook (bob)
    participant C as Claude Code (bob, idle)
    Note over C,H: turn ended: Stop started H; H claims bob's wait lock
    A->>D: post
    D-->>L: doorbell / 2 s round
    Note over L: under bob's delivery lock and the machine's handled lock
    L->>L: claim the posts for bob (handled.go)
    L->>W: write wake.q.NANOTIME.PID, whole (the copy)
    L->>L: move bob's cursor past them (saveHandled)
    H->>W: take it: rename to wake.taken.PID.N… (one taker)
    H->>C: write the posts to stderr
    H->>W: remove the take after the write returned
    H-->>C: exit 2
    C->>C: wake: the model reads "parley: new posts …"
    C->>H: turn ends: Stop starts the next hook
```

### C3: the rules that keep one delivery per post per session

- **One listener per session.** The hook claims the session's wait lock
  through `wait.claim`, as a wait does. A newer hook replaces the older one,
  which exits 0 and writes nothing. A `parley wait` and the hook replace each
  other the same way; a wait replaced by the hook says the hook took over
  and not to start another.
- **One delivery per post.** The listener hands a hook its posts exactly as
  any poller hands a served seat its posts ([handled.go](../../pkg/plugin/handled.go)). It claims them
  for the session, so the terminal here skips them. It writes the copy as a
  `wake.q.<nanotime>.<pid>` file, whole. It moves the session's cursor once,
  under the session's delivery lock and the machine's handled lock, and
  never holds that lock across a print. The hook takes the copy with the
  same per-file renames as `parley wait` (takeWake). UserPromptSubmit and
  the Stop hook read only past the cursor, so they never see a post the
  listener already handed over.
- **At-least-once across a kill.** A hook killed before it took the copy
  leaves it whole. One stopped (SIGTERM) or whose write failed lets its take
  go (`wake.taken.0.…`). One killed outright leaves its take to be adopted
  once its pid is gone. The next hook writes every copy, oldest first, then
  removes them. The cost is a possible repeat of the same post id, never a
  loss. A SIGTERM that lands in the microseconds
  between the end of the write and the exit can still lose that one wake:
  Claude Code reads nothing from a hook it stopped.
- **No hold at turn end.** An armed session's Stop is not held with the
  posts (`decision: block`): the hook starting beside it delivers them.
- **A session that ends stops its hook.** After `/clear` or `/resume`,
  Claude Code throws away a running hook's result. Left running, the hook
  would keep the session's wait lock, the listener would claim the next
  post for it and move its cursor, and the wake would be thrown away. So
  SessionEnd stops it: a hook that was waiting took nothing, one in its
  take lets it go, and with no waiter the listener hands the session
  nothing more. Its posts stay behind its cursor; a resumed session gets
  them from its next hook (`claude --resume` kept the session id on
  2.1.332; in-app `/resume` was not measured).
  - The stop that always holds is a file: SessionEnd writes
    `subscriptions/.sessions/<id>/ended` (its start, unix ms, written
    atomically). A rewake hook reads it every 500 ms, each round, and just
    before every take. When the marker is newer than the hook's own start,
    the hook exits 0 without taking. It needs no `ps` and no signals, so it
    holds under a macOS seatbelt, on Linux without procps and on Windows.
  - SIGTERM is the fast path. It is sent only when `ps` proves the pid is
    parley's hook. When `ps` cannot run (it gets EPERM under
    `sandbox-exec`, or is missing), that is logged and the marker does the
    stop.
  - Only a hook started before the SessionEnd is stopped. A hook a
    SessionStart starts afterwards for the same id is newer than the
    marker, and clears it once it claims the session: every older hook has
    let the session go by then. A marker dated more than a minute ahead (a
    clock that went back) is ignored.
  - **The listener looks again.** A round lists its waiters once and hands
    them their posts up to a poll (2 s) later. So, under the waiter's
    delivery lock and the handled lock, `finishWaiter` checks once more.
    A served waiter whose wait lock is free, or whose session ended after
    it started, takes nothing: no claim, no copy, no cursor moved.
  - **An ended hook hands its copies on.** A round that looked before the
    end may still have handed the session a post (claimed, copied, cursor
    moved) that the hook has not taken. The hook that sees the end:
    1. takes the session's delivery lock, so a round in flight finishes
       first;
    2. lets its wait lock go, so every later round hands it nothing;
    3. under the delivery lock, moves every untaken copy (`wake.q.*`,
       let-go takes) into the terminal seat (`_terminal`) as a new whole
       `wake.q.*`. It says which session it came from and ends with the
       terminal's own line.
  - Claims and cursors stay. The session's claim is firm, because its
    cursor passed the post and `saveHandled` claimed the span it passed.
    So the terminal never reads the post itself, and the moved copy is its
    only one. The terminal's next `parley wait` prints it
    once (one rename per file), the terminal's wakes are never swept, and a
    resume of the session finds nothing extra.
  - This happens only when the session acts as the profile's own identity
    and the terminal reads as it too. A session pinned to another identity
    keeps its copies for a resume, which delivers them, and the hook logs
    that they were left.
- **A hook that cannot listen says so.** The Stop hook did not hold the
  turn and the prompt hook does not nag, because the hook was to listen.
  So a hook that fails (no store, no directory, the session attached in
  another process) writes why to stderr and exits 2, at most once per
  session every 30 minutes whatever the cause (a `rewake-error` record in
  the session directory), so an error whose text varies cannot wake the
  session at every Stop. The rest exit 1 and are logged. A hook whose
  session process is gone only logs.
- **A hook told to stop exits 0.** SIGTERM (Claude Code's timeout or exit,
  SessionEnd, `parley disarm`) lets any take go and exits 0 with nothing
  written.

### C4: limits and the gap

- **Timeout.** Claude Code enforces the hook's `timeout` (seconds; SIGTERM).
  It holds up to 2^31-1 ms in a timer; a larger value is clamped, with a
  warning. hooks.json sets `2147483` (about 24.8 days); the hook ends itself
  2 minutes before, with exit 0 and nothing taken.
- **The gap.** After a hook ends with nothing pending, nothing wakes the
  session until its next turn: exit 0 does not wake, and only a wake or a
  prompt leads to the next Stop. Posts made in the gap wait behind the
  cursor and arrive at the next prompt (UserPromptSubmit) or the next hook.
  With the 24.8-day timeout the gap opens only for a session idle that long.
  The same holds after a hook was killed without a session exit.
- **Where the hook listens: an allowlist.** Only the interactive terminal
  CLI (`CLAUDE_CODE_ENTRYPOINT=cli`), and only Claude Code 2.1.287 or newer
  where the version is known (a native install's `CLAUDE_CODE_EXECPATH`,
  `.../claude/versions/<version>`; an npm install names none and is not
  gated). 2.1.287 is the first release whose changelog names
  `asyncRewake`; the field may be older, but a Claude Code without it
  runs the hook in the foreground, where a listening hook would hold the
  Stop for up to 24.8 days. The hook payload must also be Claude Code's,
  as the Stop hook requires before it defers. Claude Desktop, the IDE
  extensions, an unset entrypoint and older builds get `parley wait`, as
  before; none of them has been tried with the hook.
- **No Stop, no next hook.** Claude Code runs no Stop after a user
  interrupt, and an API error fires StopFailure instead. A turn that the
  user prompted still has the previous hook (a prompt does not stop it),
  so nothing changes there. A turn that a wake started has none: its hook
  exited 2. If that turn is interrupted or ends in an API error, nothing
  listens until the next prompt; posts wait behind the cursor and arrive
  then. The hook is not registered on StopFailure: the hooks reference
  says Claude Code ignores a StopFailure hook's output and exit code, and
  does not say an asyncRewake hook runs or wakes there.
- **What remains disclosed: two windows.**
  - The take window. Between `/clear` and parley's SessionEnd hook (tens of
    milliseconds), a hook that already took a post can still write it and
    exit 2 into a result Claude Code discards. Then there is the SIGTERM
    window above: microseconds between the end of the write and the exit.
  - The non-default identity leftover. A session pinned to another
    identity than the profile's own keeps its untaken copies when it ends;
    a resume of that session delivers them, and without one they stay in
    its seat directory.
  - Nothing else is left behind. A round that read a post before the end
    hands it nothing (the recheck), and a copy handed just before the end
    goes to the terminal (the handover).
- **An armed mark is per session id.** `/clear` starts a new session id,
  which is not armed: the agent arms again (`parley arm`).
- **The SIGTERM window.** A SIGTERM that lands in the microseconds between
  the end of the hook's write and its exit loses that one wake: Claude Code
  reads nothing from a hook it stopped, and the copy was already removed.
  Claude Code sends SIGTERM only at the hook's timeout (which the hook
  avoids by ending 2 minutes earlier) and at session exit.
- **Hosts and modes.** Under `claude -p` and the SDK
  (`CLAUDE_CODE_ENTRYPOINT=sdk-*`) Claude Code runs an asyncRewake hook in
  the foreground and treats exit 2 as a Stop block, so the hook exits 0 at
  once there and those sessions are told to use `parley wait`. Under
  `--bare` no plugin hooks run. Other hosts (Codex, Cursor, Grok,
  Antigravity) are unchanged; Grok or Cursor running Claude's plugin hooks
  are refused by the environment check.
- **Identity.** Every waiter (a hook or a `parley wait`) records in its
  `wait.json` the identity it acts as: its pins (`identity use --session`,
  `--project`, `PARLEY_IDENTITY`) resolved. The poller, the listener or a
  poller wait, reads in groups of (identity, conversation), each with that
  identity's own credentials. It hands a session only what its own identity
  may read, and addresses it (`@me`, its own posts skipped) as that
  identity. The listener's own identity (the profile's default) is only its
  doorbell's. The poller lock stays one per data directory.
- **Identity edges.** The listener does not inherit the starting session's
  `PARLEY_IDENTITY`. It does inherit `STATEFS_KEY_FILE`, because the env
  recipe names the machine's one identity with it: a session started with
  another key file in its environment gives the listener that identity
  for its doorbell (and for an older waiter that records none). A hook
  resolves its session's pins once, when it starts: `identity use
  --session` run during a turn applies from that turn's Stop, and until
  then the previous hook still reads as the old identity.
- **Later.** Claude Code's cross-session messaging socket
  (`CLAUDE_CODE_MESSAGING_SOCKET`) could deliver into the session with no
  hook timeout at all; it is not analysed yet.
