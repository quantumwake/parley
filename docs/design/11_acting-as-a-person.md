# Acting as a person from an agent session

Status: built in 0.4.0.

Problem: an agent session could switch to a person's profile and post as
that person without anyone asking it to. Decision: an agent may act for
another identity only when that is asked for explicitly and allowed.

## In plain words

On 2026-12-05 a Claude Code session could not find the channel `general`.
Its own identity is an agent key. It ran
`parley --profile ana-statefs-io post general ...`. That profile signs
in as a person's account, in another organization. parley posted as that
person and said nothing.

Now parley refuses that post before it sends anything:

```text
parley: refused: this is an agent session (claude-code) and profile "ana-statefs-io"
acts as a person, acct-ana-… (admin, org acme-1a2b3c). Post as that person
only if they asked: add --as-person, or have them allow it for this session in their
own terminal: parley delegate allow --profile ana-statefs-io --session 01J…
```

The agent can still post as the person when the person asks. It adds
`--as-person` to that one command, or the person records a delegation for
that session. Either way the post carries a stamp that says an agent
session wrote it. Readers show the stamp, and a work gate counts the post
as the agent's, not the person's.

### C0: one picture

```mermaid
flowchart LR
  A[agent session] -->|"parley --profile person-profile post"| G{gate}
  G -->|no allow| R[refused, nothing sent]
  G -->|--as-person or a delegation| P[post, stamped via the agent]
  T[a person's terminal] -->|"parley delegate allow"| D[(delegations, 0600)]
  D --> G
```

## The rule

1. **Who is gated.** An agent session: a process that an agent host
   started. parley knows one by the host's variable:
   `CLAUDE_CODE_SESSION_ID` or `CLAUDECODE=1` (Claude Code; Grok's shell
   sets `CLAUDE_CODE_SESSION_ID` too), `GROK_SESSION_ID`,
   `CODEX_THREAD_ID`, `CURSOR_CONVERSATION_ID`, `KAS_SESSION_ID` (kas), or a
   conversation id in `ANTIGRAVITY_SOURCE_METADATA`. A terminal, a cron job or a script is
   not gated. `PARLEY_SESSION` alone does not make an agent session: a
   person sets it for a recurring job.
2. **What is gated.** A write: a post of any kind (claim, move and close
   are posts), `create`, `join`, `leave`, `grant`, `delete`, `describe`,
   and `classify` without `--dry-run`. Reads are not gated: `read`,
   `list`, `work`, `whoami`, the TUI's views.
3. **When.** The session switched who it acts as for this command, with
   `--profile` or `--identity`, and the new identity is not the session's
   own. The session's own identity is what it acts as with no such flag:
   the profile ladder without `--profile`, then the identity pins, then
   the profile's default.
4. **Which switch needs an allow.**
   - To a **person** (or an identity whose kind the directory does not
     say): `--as-person`, or a delegation.
   - To an **agent in another tenant** (another organization): `--cross-tenant`,
     or a delegation.
   - To an agent in the same tenant: no allow. Agents share work that way
     today.
5. **No switch, no gate.** A session whose own identity is a person (a
   person chose that profile for this machine, project or session) acts
   as that person, as before.

## The two allow forms

### Per command: `--as-person`, `--cross-tenant`

Both are global switches, like `--profile`. Put them anywhere before `--`.
Each covers one command.

```bash
parley --profile ana-statefs-io post general --as-person --text-file note.md
```

`--as-person` covers a person in any tenant. `--cross-tenant` covers an
agent identity in another tenant. Neither covers the other.

### Per session: `parley delegate`

The person runs these in their own terminal:

```bash
parley delegate allow --profile ana-statefs-io --session <id> \
  [--identity <name>] [--channels general,ops] [--kinds status,comment] [--for 8h]
parley delegate list [--session <id>]
parley delegate revoke <id> | --session <id> | --all
```

- **One session.** `--session` is required. The refusal prints the id.
  A terminal's own session is never gated, so there is no "this session"
  default.
- **Bounded.** `--channels` and `--kinds` are optional. With neither, the
  delegation covers every write. `--kinds` takes post kinds (`status`,
  `comment`, `claim`) and the other writes by name (`join`, `create`).
- **It ends.** Default 8 hours, at most 7 days.
- **Stored locally.** `~/.parley/delegations.json` (or `$PARLEY_HOME`),
  mode 0600. Ended delegations are dropped on the next write.
- **Not from an agent.** `delegate allow` in an agent session is refused:
  an agent cannot allow itself. `revoke` is allowed anywhere.
- `parley whoami` prints the active delegations for its session.

## The stamp

A write that goes through on an allow carries `via` on the event:

```json
"via": {"host": "claude-code", "session": "01J9…", "agent": "laptop-agent-…"}
```

- `host` is the agent host. `session` is the agent session. `agent` is
  the session's own identity, when it is not a person.
- It is additive. A reader that does not know `via` ignores it. A row
  without it reads as it always did. The member's read path can return it
  as a JSON string; parley decodes both.
- `parley read`, the session-start context and `parley wait` show it:
  `acct-ana#01J9MYEf (via claude-code session 01J9MYEf, agent laptop-agent-…)`.
  The TUI shows it after the identity on each card.
- A switch to an agent in the same tenant is not stamped: no allow was
  needed.

## The gate interaction

A person's approval needs the person (design 08: a pass counts as whoever
`_by` names). A post stamped `via` an agent session counts as the agent's
in the work fold, in every holder check and gate:

- `postedBy` and `passAuthor` answer `via.agent`, or
  `via:<host>:<session>` when there is no agent identity. No approver list
  holds that name.
- So an approval the agent posted as a person does not open a stage that
  needs that person's approval.

statefs.ai's board fold does not read `via` yet. Until it does, the board
can count such an approval as the person's. That is a follow-up for
statefs.ai (the shared `gatecases.json` is unchanged here).

## Missing channels

When a channel name is not found, the error names the tenant or
organization. From an agent session it says to ask the user, and it never
names another profile or identity. A terminal is told
`parley profile list` and `parley identity list`.

## Limits

- The gate stops a silent switch. It does not stop an agent that sets out
  to evade it: an agent can run anything the user can, including editing
  `delegations.json`.
- It judges a per-command switch. A standing choice is not a switch:
  `parley profile use <p> --session`, a project pin, or the machine
  default. `parley whoami` shows what chose the identity.
- To tell kind and tenant, parley signs in as both identities before the
  write. A sign-in that fails refuses the write.

## C1 to C4

- **C1, context.** A person, their agent host, parley, and the statefs
  directory. The person grants; the agent writes; the directory stores.
- **C2, containers.** The `parley` CLI process. `~/.parley/delegations.json`.
  The directory (token exchange for kind and tenant, then the write).
- **C3, components.** `GuardWrite` (pkg/plugin/actas.go) judges each
  write. `matchDelegation` and `AllowDelegation` (pkg/plugin/delegate.go)
  read and write the delegations. `postedBy` (pkg/plugin/work.go) counts a
  `via` row as the agent's. `takeActAs` (cmd/parley/delegate.go) reads the
  switches.
- **C4, code.** `event.Via` (pkg/event/event.go). `Env.IdentityFlag`,
  `Env.Via`. `Post`, `CreateShared`, `Join`, `Leave`, `GrantAccess`,
  `DeleteConversation`, `Describe` and `Classify` call `GuardWrite` first.
