# parley for statefs.io; statefs.ai as an extension

Status: **proposed.** Only the removal of the legacy default (the update
below) is built.

Problem: parley carries a statefs.ai client that every install builds in.
Decision: parley is for statefs.io; the statefs.ai features move out into an
extension that lives in a separate repo.

> **Update, 0.4.0:** the legacy default is removed. `DefaultStatefsAI` is
> empty, `agentaccess.Base()` has no fallback, and an enrollment link no
> longer turns statefs.ai on. A machine with no profile uses statefs.ai
> only when `STATEFS_AI_APP` or `config.json`'s `statefs_ai` names it.
> Rows A10, B12 and B18, the "Legacy profile, nothing set" row, and open
> question 6 describe the code before this change.

Every citation is parley `main` as of 0.3.105, read on
2026-12-05. No production system and no statefs.ai server was contacted.

This record narrows an earlier split proposal, which is not in this repo,
on one point. That proposal put work claims and objectives in the
statefs.ai extension. This record keeps **the workflow board in core**: posts, work claims,
stages, moves, gates, objectives and assessments. Only where a channel's
workflow definition comes from may be statefs.ai's.

## In plain words

parley talks to two services today:

- **statefs.io**, the directory and its members. Every post, read, wait,
  join and captured session goes there.
- **statefs.ai**, at `https://app.statefs.ai`. parley signs in there with
  the machine's identity key. It then reads four things and sends one:
  - the seat's **persona** (instructions added at session start);
  - each followed channel's **workflow** (stages, who works each stage,
    approvers, objectives);
  - the **channels this identity was granted**, which parley joins on its
    own;
  - **presence** (listening, thinking, working), sent on hooks and waits.

All of that lives in one package, [`pkg/agentaccess`](../../pkg/agentaccess). [`pkg/plugin`](../../pkg/plugin) calls it
in four places (`workflow.go:85`, `:102`, `persona.go:51`,
`presence.go:63`) and checks the on/off rule in eight
(`workflow.go:141`, `:264`, `:308`, `persona.go:62`, `projectjoin.go:19`,
`presence.go:40`, `:71`, `:204`). Everything else that says "statefs.ai"
is wording, configuration, or comments.

The proposal:

1. **The board stays.** `parley post request|claim|move|close`, stages,
   the gate rule of [design 08](08_one-gate-rule.md) and its shared test cases stay in parley.
2. **The statefs.ai client leaves.** It becomes `parley-statefs-ai`, a
   small program in a separate repo. parley starts it only when a profile
   names it. It speaks parley's existing extension protocol ([`pkg/ext`](../../pkg/ext))
   over stdin and stdout.
3. **Each call site asks a port.** Session start asks the `persona` and
   `workflow` ports, a move asks the `workflow` port, and so on. With no
   extension, every port has a null answer, and parley says plainly what
   is absent.
4. **One parley binary for everyone.** A statefs.ai machine runs the same
   `parley` as a statefs.io machine, plus one extension program. The
   Claude plugin, the launcher and `parley update` need no edition logic.

### A worked example

Ana runs a review agent on a statefs.io channel `payments`. She types
`parley post payments --kind move --reply-to <claim> --stage deploy`.

- **Today, statefs.ai off:** the move posts. No gate is checked, and
  nothing says so.
- **After, no extension:** the move posts, and parley prints one line:
  `no workflow for payments: this move was not checked against a stage
  gate`. The line appears only when a gate would have been asked: a
  `--stage` move on a card that already has a stage
  (`shared.go:514-516`). When an extension is configured but times out
  or is down, the line says so instead: `the workflow for payments could
  not be read: ...`.
- **After, with `parley-statefs-ai`:** the extension reads the channel's
  workflow from statefs.ai. parley's own gate rule (`gateOf`,
  design 08) decides from it. The result is the same as today on
  statefs.ai.

## Inventory

Read from the code, not the docs. 26 non-test Go files under [`cmd/`](../../cmd) and
[`pkg/`](../../pkg) mention statefs.ai, plus 5 under [`test/e2e`](../../test/e2e) and 43 test files
(`grep -rliE 'statefs\.ai|statefsai|statefs_ai|agentaccess'`).
`pkg/agentaccess` has exactly three importers: `pkg/plugin/workflow.go:11`,
`persona.go:12` and `projectjoin.go:11`.

Classes: **(a)** moves to the extension, **(b)** generalises into core
against statefs.io, **(c)** deleted.

### The statefs.ai client and its switch

| # | Where | What it does | What a user sees | Class |
|---|---|---|---|---|
| A1 | `pkg/agentaccess/agentaccess.go:32-37`, `:72-94`, `:465-571` (`Audience`, `DefaultBase`, `Base`, `Sign`, `bearer`, `do`, `refusal`) | Signs `{sub, aud: "statefs.ai/agent", iat, nonce}` with the identity's ed25519 key and trades it at `POST /api/v1/agent/token` for a 15-minute bearer | Nothing directly; every feature below depends on it | a |
| A2 | [`pkg/agentaccess/tokencache.go`](../../pkg/agentaccess/tokencache.go) | Keeps that bearer in `<data>/tokens/<hash>.json`, mode 0600 | One sign-in per 15 minutes instead of one per process | a |
| A3 | `agentaccess.go:172-207` `Persona` | `GET /api/v1/agent/persona?session=<seat>` | The persona text at session start | a |
| A4 | `agentaccess.go:209-303`, `:401-436` `Workflow` and its types | `GET /api/v1/agent/channel/<ns>/workflow` | Stages, placements, approvers, objectives | a (client); the **shape** becomes a core type (B1) |
| A5 | `agentaccess.go:316-361` `Channels` | `GET /api/v1/agent/channels?session=<seat>` | Channels granted to the identity | a |
| A6 | `agentaccess.go:138-170` `Presence` | `POST /api/v1/agent/presence` | The seat's chip in Studio | a |
| A7 | `pkg/plugin/workflow.go:21-82` (`ErrStatefsAIOff`, `statefsAIBase`, `presenceOn`, `agentClient`) | The on/off rule and the one place a client is built (identity file, fence, user agent, token dir) | Whether anything goes to statefs.ai | a |
| A8 | `workflow.go:84-107` (`fetchWorkflowFromAPI`, `grantedChannels`), `persona.go:44-56` (`fetchPersonaFromAPI`) | The fetches the board code calls | as A3-A5 | a: they become the extension's handlers |
| A9 | `pkg/plugin/presence.go:19-102` (`sendPresence`, `touchPresence`'s back-off and jitter), `:228-241` (`PresencePing`'s `DownUntilMs`) | Builds the ping. When statefs.ai fails it backs off: in a wait from 5 s doubling to 60 s, and in hooks for a jittered 30-90 s | A down statefs.ai costs nothing | a |
| A10 | `pkg/plugin/config.go:21`, `:35-37` (`Config.StatefsAI`, `DefaultStatefsAI`), `:164-194` (to and from a profile); `hook.go:50`, `:67`, `:162-168` (`Env.StatefsAI`, `Env.Presence`, the legacy default chain); `plugin/profile.go:329-350` | The API URL: `STATEFS_AI_APP`, else `config.json`'s `statefs_ai`, else **`https://app.statefs.ai` for every legacy machine** | A legacy machine talks to statefs.ai with no setting at all | a (core keeps reading the old keys only to migrate, see Migration) |
| A11 | `pkg/profile/profile.go:125-137`, `:148`, `:190-196`, `:229-233` | The `statefs_ai` block in `profile.json`: `api`, `presence`; refused for `oss` edition and for `oidc` auth | `parley profile show` says "statefs.ai: off" or the URL | a (becomes the extension entry's `config`) |
| A12 | `cmd/parley/profile.go:147`, `:167-172`, `:223-226`, `:254`, `:311`, `:319` | `profile create --statefs-ai URL`; list and show notes | A flag and two lines | a: the setting moves into the extension entry's `config`. Core's generic `parley extension set statefs-ai api=URL` writes it, because an extension verb cannot write the profile (`verb.run` carries only `{actor, verb, args, cwd}`, `types.go:233-238`) |
| A13 | `cmd/parley/main.go:1239`, `:1255-1256`, `:1697-1699` | `parley config --statefs-ai URL`; `--statefs-ai ""` removes the block (`config.go:188-190`); `reenrolled` carries it across an enrollment | A flag | a, as A12. `--statefs-ai ""` maps to `parley extension remove statefs-ai` |
| A14 | `STATEFS_AI_APP` (`plugin/profile.go:224`, `agentaccess.go:74`, `hook.go:162`) | Moves the API | Dev and test installs | a: the extension's own variable, passed only when the profile entry lists it |
| A15 | `README.md:7-45`, `:153`, `:162`, `:179`, `:216`, `:251` | Studio, the `app.statefs.ai` installer, `PARLEY_RELEASE_TOKEN` | First thing a reader sees | a: to the extension repo's README. The core README already leads with statefs.io |

### The board and session start: core logic, statefs.ai source

| # | Where | What it does | What a user sees | Class |
|---|---|---|---|---|
| B1 | `workflow.go:139-189` `workflowContext`, `:195-258` `stageIsMine`, `formatWorkflow` | At session start, for each followed channel (at most 5): the stages in order, "yours", your checks, objectives | A `Workflow:` block in the agent's context | b: core formats; the definition comes from the `workflow` port |
| B2 | `workflow.go:263-301` `workflowGate`, `gateOf`, `stageApprovers`; called at `shared.go:509-518` | What a move out of a stage needs (pass, approval, evidence), for `checkWork` | A refused move says why | b: core decides, as design 08 requires; the definition comes from the port |
| B3 | `workflow.go:307-339` `stageRecipients`; called at `shared.go:487-497` | A request on a stage with no `--to` is addressed to the seats placed there | `routed to stage review: builder, tester` | b |
| B4 | `projectjoin.go:15-146` (`joinGranted`, `JoinGranted`, `joinGrantedChannels`, `joinName`, `plainChannelName`); `workflow.go:144`; `cmd/parley/main.go:1045` (`parley arm`) | Joins granted channels this session doesn't follow: ids only, names sanitised, the subscription cap, "left by hand stays left", then arms | `joined payments (granted)` | b: core keeps every rule; the list comes from a `channels` port |
| B5 | `persona.go:15-42` `seatSession`, `tmuxSessionName`; `:58-85` `personaContext`, `formatPersona` | The seat's name (the tmux session on Cloud, else the handle); the `Persona "name":` block | The persona in context | b: core names the seat and formats; the text comes from the `persona` port |
| B6 | `presence.go:104-226` (hook state file, `hookPresence`, `waitPresenceState`), `:243-258` `spawnPresence`; `main.go:1674-1690` `cmdPresence`; `wait.go:428` `touchPresence` | Records the session's state locally and spawns a detached ping | `parley seats` (`seats.go:77`) and `handled.go:428` read the local file | b: the local state stays core; the spawn happens only when an extension fills `presence` |
| B7 | `hook.go:769-774`; `workflow.go:18-19` (`workflowTimeout`); `main.go:1044` | Three budgets: persona and workflow at session start share 2 s; a move's gate and a request's routing get 3 s; `parley arm`'s join gets 3 s | Nothing waits longer | b: the same budgets. The host's `CallTimeout` (default 2 s, [PROTOCOL.md](../../pkg/ext/PROTOCOL.md) "Deadlines") is set per call to the caller's budget. A cold stdio start, `hello` and the `identity.assert` round trip all fit inside it |
| B8 | [`pkg/plugin/testdata/gatecases.json`](../../pkg/plugin/testdata/gatecases.json), `gatecases_test.go:16-52` | The gate cases parley and statefs.ai's board share, pinned by SHA-256 | — | b: stays in core, unchanged; the statefs.ai copy keeps checking the hash |
| B9 | `pkg/plugin/floor.go:19-25` `MinServer`, `MinServerNeed` | The statefs floor, justified by statefs.ai's sign-in | A floor notice | b: core states its own need; the extension adds its own notice |
| B10 | `hook.go:715`, `:730`, `:748`, `:785-823`; `shared.go:1399` | Session-start and wake lines started with the statefs.ai product name; the not-enrolled line pointed at a statefs.ai organization | Every session's first line | b: done in 0.4.0: `parley:`, and the advice names statefs.io (`parley login`, or `parley enroll` with an admin's URL) |
| B11 | `main.go:183-196`, `:243-253`, `:290`, `:366`, `:371`, `:1135-1136` (`errConsoleGone`), `:1300`, `:1403` | Help text, the removed console's message, `status` and `config` lines | `parley help`, `parley status` | b: statefs.io wording; `status` lists extensions and what each port is backed by |
| B12 | `pkg/enroll/url.go:25`, `:36`, `:79`; `main.go:523-531` | An enrollment link may carry `statefs_ai=`; `parley enroll` on a legacy profile saves it. Session-start auto-enroll never saves it (`hook.go:814-820`) | Silent when saved; one line when a profile keeps its own (`main.go:530-531`) | b: core still parses it, saves nothing, and says the link came from statefs.ai and how to add the extension |
| B13 | `pkg/profile/profile.go:73`, `:185-192`; `cmd/parley/profile.go:255` | `edition: "statefs.ai"` is recorded, `oss` refuses a `statefs_ai` block | — | b: core warns when a `statefs.ai` profile has no `statefs-ai` extension |
| B14 | `work.go:795-801`, `:845` | "a project is the project's id from statefs.ai" | A refused post | b: "a project id" |
| B15 | `STATEFS_AI_DATA`, `_STORE`, `_THINKING`, `_REDACT`, `_CONFIG`; `~/.statefs-ai` (`hook.go:145-158`, `plugin/profile.go:201`, `:217-227`, `:306`, `:345`, `:352`, `:366-372`, `sessions.go:121`, `storeenv.go:17`, `:69`, `daemon.go:461-463`, `config.go:41`, `:53`; and every `~/.statefs-ai` literal, e.g. `main.go:1150`, `setup.go:188`, `uninstall.go:17-60`, `:169`, `:404`, `tui/identities.go:87`, `scripts/parley:3-22`) | Core settings with the old product's name | Env names, the data directory | b: `PARLEY_*` names, the old ones kept as aliases; the data directory does not move |
| B16 | `install.sh:2-5`, `:45`; `install.ps1:1-3`, `:30`; `Makefile:1`; `.claude-plugin/plugin.json:3-5`; `.claude-plugin/marketplace.json:12-24` | "statefs.ai parley", "sign in at app.statefs.ai" | Install output, the plugin's name | b |
| B17 | `docs/architecture/*`, [`docs/RUNBOOK.md`](../RUNBOOK.md), [`docs/tutorials/01_local-oauth-on-kind.md`](../tutorials/01_local-oauth-on-kind.md), [`docs/reference/02_swarm.md`](../reference/02_swarm.md) | Describe statefs.ai calls as part of parley | — | b. The design records stay as written: they are history |
| B18 | `test/e2e/kind/doc.go:27-61`, `parley.go:147-153`, `kills.go:643-652`, `scenarios.go:891-894`; `test/e2e/accounts/main.go:337-342` | Point `STATEFS_AI_APP` at a dead port so presence stays home; `trapControl` proves an unset variable reaches `app.statefs.ai` | — | b: the control becomes "core never reaches statefs.ai, set or not" |
| B19 | `pkg/ext/doc.go:6-12` | Says work claims, objectives, personas, presence, people search and delivery workflows are statefs.ai's | — | b: reword to this decision |
| B20 | `pkg/event/event.go:81` `SourceProduct = "statefs-ai"` | A value written into rows | Rows' `source` | b: **stays as it is**. The rows do not change, and readers match on it |
| B21 | `cmd/parley/main.go:460` | The enroll key label defaults to `statefs-ai@hostname` | The directory's key list | b: `parley@hostname` for new keys; old labels stay |
| B22 | `pkg/plugin/hook.go:498-502` | Migrates the old Claude plugin data dirs `statefs-ai-statefs-ai` and `statefs-ai-inline` | — | b: keep while old installs exist |

### Dead code and stale references

| # | Where | Why it goes | Class |
|---|---|---|---|
| C1 | `agentaccess.go:60-70` `Agent`, `Person`, `:120-136` `People`, `:438-463` `get` (its only caller is `People`) | No non-test caller. `pkg/plugin/profile_test.go:564`, `tokencache_test.go` and `agentaccess_test.go:151-218` use `People` as a probe; they move to `Channels` in the same change. `ErrLookupOff` stays: `refusal` returns it for every 403 (`:556-557`), so it moves with A1 | c |
| C2 | `pkg/profile/profile.go:131` `StatefsAI.People` | Read by nothing | c (still parsed so an old file loads; see Migration) |
| C3 | `agentaccess.go:305-314` `AgentProject`, `:363-399` `Projects`, `ErrNoProjects` | No caller | c |
| C4 | Comments citing statefs.ai issues or designs as the authority: `work.go:86`, `:392`, `:410`, `:528`; `shared.go:488`; `lodestar.go:10-11`; `initiative.go:13`; `oidc.go:24`; `netfence.go:8`; `update.go:42`; `tui/center.go:19` | A public repo should cite its own design records (03, 05, 08) | c |

**Counts: 15 move, 22 generalise, 4 delete** (41 touchpoints).

Not touched: delivery gates ([`pkg/plugin/gates.go`](../../pkg/plugin/gates.go), [`04_delivery-gates.md`](04_delivery-gates.md)) never call
statefs.ai. The wake rule, work claims and objectives ([`work.go`](../../pkg/plugin/work.go),
[`lodestar.go`](../../pkg/plugin/lodestar.go)) are core by this decision; only the comments in C4 change.

## C0 — the one picture

```mermaid
flowchart LR
    agent["your agent sessions"] --> parley["parley<br/>post · read · wait · board · capture"]
    parley --> io[("statefs.io<br/>channels and sessions")]
    parley -. "only if this profile names it" .-> ext["parley-statefs-ai<br/>(separate program)"]
    ext -. "personas · workflows · granted channels · presence" .-> ai["statefs.ai"]
```

parley works on statefs.io by itself. A statefs.ai customer adds one
program, and parley asks it four questions.

## C1 — who talks to whom

Today:

```mermaid
flowchart LR
    agent["agent session<br/>Claude · Codex · Cursor · Grok · Antigravity"] --> p["parley"]
    p -->|"tokens, posts, reads, tails"| dir["statefs.io<br/>directory + members"]
    p -->|"sign-in, persona, workflow,<br/>channels, presence<br/>(legacy default: always on)"| ai["statefs.ai API<br/>app.statefs.ai"]
    ai -->|"verifies the key; grants"| dir
    board["statefs.ai board"] -->|"reads the same rows"| dir
```

After:

```mermaid
flowchart LR
    agent["agent session"] --> p["parley (core)"]
    p -->|"tokens, posts, reads, tails"| dir["statefs.io"]
    p -->|"JSON-RPC on stdin/stdout,<br/>only when enabled"| x["parley-statefs-ai"]
    x -->|"sign-in, persona, workflow,<br/>channels, presence"| ai["statefs.ai API"]
    ai --> dir
    board["statefs.ai board"] -->|"reads the same rows"| dir
```

The rows do not change. The board in statefs.ai reads what parley writes,
as before.

## C2 — containers

```mermaid
flowchart TB
    subgraph machine["one machine, one uid"]
        plugin["Claude plugin launcher<br/>scripts/parley"]
        core["parley binary<br/>(quantumwake/parley)"]
        xbin["parley-statefs-ai binary<br/>(separate repo)"]
        cfg[("profile.json or config.json<br/>extensions: [{name, command, config, ...}]")]
        data[("profile data dir<br/>identity key · presence file · ext/statefs-ai/")]
    end
    plugin --> core
    core --> cfg
    core --> data
    core -- "starts by absolute path,<br/>minimal environment" --> xbin
    xbin -- "own state only:<br/>ext/statefs-ai/ (token cache)" --> data
    core --> io[("statefs.io")]
    xbin --> ai["statefs.ai"]
```

| Container | Repo | Holds |
|---|---|---|
| `parley` | quantumwake/parley (public) | Everything in B, the protocol host, null answers |
| `parley-statefs-ai` | a separate repo (name open) | Everything in A: the client, the token cache, presence back-off |
| `profile.json` / `config.json` | the machine | A new `extensions` list. The old `statefs_ai` key is still read, see Migration |
| install script | statefs.ai serves it, as today | Installs both binaries, writes the extension entry |

## C3 — components

```mermaid
flowchart TB
    subgraph core["parley core"]
        start["session start<br/>(hook.go:769)"]
        post["Post: move, request<br/>(shared.go:487-518)"]
        arm["parley arm<br/>(main.go:1045)"]
        pres["presence spawn<br/>(presence.go)"]
        board["board rules<br/>gateOf · stageRecipients · formatWorkflow<br/>joinGrantedChannels · formatPersona"]
        host["ext.Host<br/>deadlines · null answers · crash handling"]
        signer["identity.assert answerer<br/>signs for allowed audiences only"]
        start --> board
        post --> board
        arm --> board
        board --> host
        pres --> host
        host --> signer
    end
    subgraph x["parley-statefs-ai"]
        h["handlers: workflow.get · channels.granted<br/>persona.get · presence"]
        cl["statefs.ai client<br/>(today's agentaccess)"]
        tc["token cache<br/>state_dir/tokens"]
        bo["presence back-off"]
        h --> cl --> tc
        h --> bo
    end
    host <-->|"stdio JSON-RPC"| h
    cl -->|"identity.assert"| signer
```

The board rules stay where they are. Each loses its `statefsAIBase(env)`
check and its `fetchX` variable, and asks the host instead. The host
answers null when no extension fills the port.

## Does `pkg/ext` carry it?

**Not as it stands.** Two facts, both from the code:

1. **The core doesn't call it.** Nothing under `cmd/` or `pkg/` outside
   `pkg/ext` imports it. Its only other importer is the sample
   [`examples/parley-ext-echo`](../../examples/parley-ext-echo). The commit that added it says so: `846b93f`
   "groundwork, not wired in".
2. **It lacks four things this split needs.** It has `persona.get` and
   `presence`, which fit. `workflow.gate` covers only one of the three
   workflow uses. Granted channels, the statefs.ai sign-in, and the
   extension's own settings have no place.

The existing `people` port (`protocol.go:42`, `host.go:597-620`) stays as
it is, unfilled. Its null answer is the identities on this machine. Core
never searches people today, and C1 deletes the only people client.

| Need | In `pkg/ext` today | Fit | Addition |
|---|---|---|---|
| Persona (B5) | `persona.get` → `{name, text}` (`types.go:155-164`) | Nearly | `Actor.seat`, so the extension asks by the same seat name core uses (`seatSession`). The host treats an empty `name` as no persona (`host.go:588`), but today a nameless persona with text is still shown (`persona.go:80-83`). The host's test becomes empty `text`, so nothing changes |
| Presence (B6) | `presence` notification `{actor, state, conversations}` (`types.go:95-102`) | Yes | State that `conversations` are namespace ids, as the ping sends today (`presence.go:43-55`) |
| Workflow at start, gate, routing (B1-B3) | `workflow.gate` → `MoveGate` (`types.go:135-153`) | Partly: the gate only, and it would put the gate rule in the extension, against design 08 | **`workflow.get`** `{actor, conversation}` → `{workflow \| null}`: the definition, in the shape `gatecases.json` already uses. Core computes gate, routing and the start text from it. `workflow.gate` is deprecated: the core never calls it |
| Granted channels (B4) | none | No | **`channels.granted`** `{actor}` → `{channels: [{namespace, name, stages?}]}`; new port `channels`. Null: none |
| statefs.ai sign-in (A1) | none. "Tokens flow from an extension, never to it", and key paths are never passed (`doc.go:54-56`, PROTOCOL "What crosses") | No | **`identity.assert`**: the first request an extension may send the host. `{actor, audience}` → `{assertion}`. The host signs with the actor's key only for an audience the profile entry lists, never the directory's own. Today every extension request is refused (`-32601`) |
| Extension settings, token cache, fence (A2, A10) | `hello` has `profile` and `directory` only (`types.go:15-20`) | No (`args`/`env` exist, `stdio/client.go:68-77`, but carry flat strings) | `hello` gains optional **`config`**: the entry's block, never secret. It is structured, it is part of the manifest-cache key, and it keeps settings out of the environment, which a child's children inherit. Then **`state_dir`** (`<profile data>/ext/<name>/`), and **`network`** (the profile's fence scope and allowed hosts, so the extension applies the same fence through [`pkg/netfence`](../../pkg/netfence)) |
| Which extensions run | PROTOCOL says "the profile names the extension and gives its command as an absolute path", but `profile.File` has no such field (`profile.go:140-153`) | No | An **`extensions`** list in `profile.json` and in legacy `config.json`: `{name, command, args?, env?, config?, audiences?}`. `parley extension add\|set\|remove\|list` writes it |

Every addition is an optional field, a new method or a new port. By the
protocol's own rule (PROTOCOL "Versioning") that is compatible with
version 1. An older parley meets `identity.assert` with `-32601`, and the
extension says which side to upgrade.

The choice is made by **which implementation sits behind a port**, not by
a flag. With no `extensions` entry, the host's null answer is the
implementation. With the entry, the extension is. No `parley enable`
feature switch is involved.

## C4 — one move, both ways

```mermaid
sequenceDiagram
    participant A as agent
    participant P as parley post (core)
    participant H as ext.Host
    participant X as parley-statefs-ai
    participant S as statefs.ai
    participant D as statefs.io
    A->>P: post move --stage deploy (card is in review)
    P->>H: workflow.get {actor, conversation: payments}
    alt extension enabled
        H->>X: workflow.get
        X->>H: identity.assert {actor, aud: statefs.ai/agent}
        H-->>X: assertion (signed by the actor's key)
        X->>S: POST /agent/token, then GET /agent/channel/payments/workflow
        S-->>X: stages, approvers
        X-->>H: {workflow}
        H-->>P: workflow
        P->>P: gateOf(workflow, "review"), checkWork (design 08)
    else no extension
        H-->>P: null
        P->>A: no workflow for payments: this move was not checked against a stage gate
    else timeout, or extension down
        H-->>P: null, with the reason
        P->>A: the workflow for payments could not be read: the move was not checked
    end
    P->>D: append post.move
```

The wire types the core would add, in Go (field names are the contract):

```go
// types.go additions, all optional on the wire.
type Hello struct {
    // ... protocol, profile, directory, host as today
    Config   json.RawMessage `json:"config,omitempty"`    // the profile entry's block
    StateDir string          `json:"state_dir,omitempty"` // <profile data>/ext/<name>/
    Network  *NetworkPolicy  `json:"network,omitempty"`   // the profile's fence
}

type Actor struct {
    // ... session, identity, participant as today
    Seat string `json:"seat,omitempty"` // seatSession: tmux session or handle
}

type WorkflowRequest struct {
    Actor        Actor  `json:"actor"`
    Conversation string `json:"conversation"` // namespace id
}

// Workflow is the definition gatecases.json already describes.
type Workflow struct {
    Stages     []Stage     `json:"stages"`
    Approvers  []string    `json:"approvers,omitempty"`
    Milestones []Milestone `json:"milestones,omitempty"`
    Objectives []Objective `json:"objectives,omitempty"`
}

type AssertRequest struct { // extension -> host
    Actor    Actor  `json:"actor"`
    Audience string `json:"audience"`
}
```

## What parley does on statefs.io with no extension

Nothing that works today stops. Each statefs.ai feature is either
absent with a message where it would have acted, or shown as absent in
`parley status`.

| Feature | With no extension | Where it is said |
|---|---|---|
| Capture, channels, post, read, wait, wake, delivery gates | Unchanged | — |
| The board: request, claim, close, move, objective, assessment; one claim holds; the pass rule | Unchanged. All of it is core | — |
| Workflow at session start (B1) | No `Workflow:` block | `parley status`: `workflow: none (no extension fills it)` |
| Gate on a move (B2) | The move posts unchecked, as statefs.ai-off does today | **New**, on a `--stage` move whose card has a stage: `no workflow for <channel>: this move was not checked against a stage gate` |
| Routing a request by stage (B3) | Posted unaddressed | **New**, on the post: `no workflow for <channel>: not routed by stage; name the seats with --to` |
| Granted channels (B4) | Nothing joined on its own | `parley status`: `granted channels: none (join with parley join <name>)` |
| Persona (B5) | None | `parley status`: `persona: none` |
| Presence (B6) | Nothing sent anywhere; `parley seats` still shows local state | `parley status`: `presence: local only` |
| A link with `statefs_ai=` (B12) | Enrolls as usual | **New**, on enroll: `this link came from statefs.ai; its features need the statefs-ai extension: <installer>` |
| A profile or config that still names statefs.ai | Everything above | **New**, at session start ("Tell the user: …", as the floor notices do) and in `status`: see Migration |

Today a statefs.io machine on the legacy profile signs in to
`app.statefs.ai` by default (`hook.go:166-168`, `workflow.go:34-38`). It
does so for presence, at each session start for persona, granted
channels and one workflow read per followed channel (`persona.go:62`,
`projectjoin.go:19`, `workflow.go:141`, `:174`), and on every `--stage`
move or request (`workflow.go:264`, `:308`). Only presence backs off
(`presence.go:89-97`, `:238`). The others try again each time. (That
statefs.ai refuses an identity it did not issue is inferred from
`agentaccess.go:40-43`, not observed.) After the split, core has no
statefs.ai address at all.

## Migration for a statefs.ai machine

### What a statefs.ai machine looks like today

| Kind | How to tell | Count risk |
|---|---|---|
| Legacy profile, nothing set | `config.json` has no `statefs_ai`; statefs.ai is on **by default** (`hook.go:166-168`) | The common case, and invisible from config alone |
| Legacy, URL set | `config.json` `statefs_ai`, or `STATEFS_AI_APP` | Dev and test installs; links that named one (`main.go:523-531`) |
| Named profile | `profile.json` has a `statefs_ai` block (`profile.go:148`) and maybe `edition: "statefs.ai"` | Few |

Evidence for the first kind, read locally, never over the network: a
token in `<data>/tokens/*.json` whose `base` is a statefs.ai host
(`tokencache.go:26-31`). It is written only after a successful sign-in
(`agentaccess.go:500-501`). The other kinds show it directly: a
`statefs_ai` key or block, or `STATEFS_AI_APP`. The presence file is
**not** evidence. Every legacy machine, statefs.io ones included, records
`sent_ms` before the ping is tried (`presence.go:204-209`).

### Order of events

1. **The extension ships first.** statefs.ai's installer installs
   `parley-statefs-ai` beside `parley` and runs `parley extension add
   statefs-ai --command <absolute path>`. The legacy default URL
   lives in the extension.
2. **A bridge release** of parley keeps today's client compiled in, as an
   in-process extension named `statefs-ai`, registered by today's rule
   (`statefsAIBase`). When the profile names an external `statefs-ai`, the
   external one is used and the built-in is not registered. Nothing
   changes for anyone who upgrades in this window.
3. **The removal release** deletes the built-in. On upgrade:
   - a machine with the extension entry: no change;
   - a machine with statefs.ai evidence and no entry: capture, channels
     and the board keep working. Session start adds one line for the
     user, and `parley status` says the same: *"statefs.ai features
     (workflows, personas, presence, granted channels) are now the
     statefs-ai extension. Install it with `<installer>`."*;
   - a statefs.io machine: no change, and no more refused sign-ins.

### Settings

- The old `statefs_ai` key (`config.json`) and block (`profile.json`) are
  read by core and handed to the `statefs-ai` entry as its `config` when
  the entry has none. No file is rewritten. `StatefsAI.People` (C2) is
  still parsed and ignored, so an old file loads.
- `STATEFS_AI_APP` reaches the extension only when the entry lists it in
  `env`. The installer adds it, with `HTTPS_PROXY` and `HTTP_PROXY`,
  because the minimal environment drops them (`stdio/client.go:90-91`).
- Old bearers in `<data>/tokens/` expire within 15 minutes. The extension
  keeps its own under `state_dir`. The installer deletes the old files.
- The Claude plugin, its launcher ([`scripts/parley`](../../scripts/parley)) and `parley update`
  change nothing: it is the same binary.
- They also never install or update the extension. The launcher builds or
  downloads only `parley` (`scripts/parley:73-83`), and so do [`install.sh`](../../install.sh)
  and [`install.ps1`](../../install.ps1). A machine set up through the Claude plugin alone gets
  the notice until someone runs the statefs.ai installer. That installer
  is also what updates the extension.

## Phases

Each phase ships alone and leaves main releasable.

1. **Say what is absent** (small, core only). Delete C1-C3, and move the
   tests that used `People` as a probe onto `Channels`. When
   statefs.ai is off, a `--stage` move or request prints its line
   (B2, B3), and `parley status` and `config` print the feature lines.
   No behaviour changes for a statefs.ai machine.
2. **Protocol additions** (core, `pkg/ext` only). `workflow.get`,
   `channels.granted`, `identity.assert` with the audience allow-list,
   `hello.config`, `state_dir`, `network`, `actor.seat`; PROTOCOL.md; the
   echo example. Nothing calls them yet.
3. **Wire the host; the built-in moves behind it** (core). `pkg/plugin`
   builds one `ext.Host` per process from the profile's `extensions`.
   The board rules (B1-B7) ask the host. Today's client becomes an
   in-process extension in this repo (the bridge). The `extensions` list
   and `parley extension add|set|remove|list` land. **No behaviour change.**
4. **The extension repo** (other repo, other people's release). Create the
   repo and move A1-A15 there as `parley-statefs-ai`, over stdio. statefs.ai's
   installer serves it and writes the entry.
5. **Remove the built-in; parley speaks for statefs.io** (core). Delete
   `pkg/agentaccess` and the bridge. The migration notice, B9-B22
   wording, and C4. A guard test fails the build if a non-test Go file
   imports `pkg/agentaccess` or the extension's module, or contains the
   host `app.statefs.ai`. The migration strings and the `statefs_ai` and
   `edition` parsing live in one allow-listed file.
6. **After public, optional.**
   - `PARLEY_*` variable names with aliases (B15).
   - A core workflow source on statefs.io: a channel's own
     `post.workflow` row, written by its creator, so B1-B3 work without
     statefs.ai.
   - Granted channels from statefs, if statefs adds a listing of the
     grants a seat holds.

At publication (0.4.0) statefs.ai is off unless named (the update above).
Phase 5, removing the built-in client, follows phases 2–4. Phase 1 is
independent.

## Risks

| Risk | Phase | What guards it |
|---|---|---|
| The built-in is removed before statefs.ai serves the extension, and statefs.ai users lose workflows, personas and presence | 5 | Phase 5 waits on phase 4 being deployed by statefs.ai; the bridge release overlaps both |
| A legacy machine relying on the default leaves no setting to detect | 3, 5 | In the bridge, the built-in's use by default logs once and adds a status line. In 5, the token-cache evidence. A machine whose sign-in never succeeded leaves none, and gets no notice; it had no working statefs.ai features to lose. The notice never stops capture |
| `identity.assert` lets an extension obtain something signed by the identity's key | 2 | Short-lived, audience-bound, only listed audiences, never the directory's audience (`agentaccess.go:32-34` relies on that split). Security review before phase 2 merges |
| The gate rule drifts between core and the board | 3-5 | `gatecases.json` and its hash stay in core. The rule runs in core on `workflow.get`'s answer, never in the extension |
| A spawned extension slows session start, a move or `arm` | 3-4 | Today's budgets (B7: 2 s, 3 s, 3 s); the host returns null past them. Measured in phase 4 with numbers in the PR |
| The extension falls behind parley, because only statefs.ai's installer updates it | 4-5 | Protocol additions are optional fields, so an older extension keeps working. `parley status` prints the extension's name and version from its manifest |
| The extension's network isn't fenced by core | 4 | `hello.network`; the extension applies it with `pkg/netfence`. It is started by absolute path only, so it is code the person chose |
| A corporate proxy breaks statefs.ai calls under the minimal environment | 4 | The installer lists the proxy variables in `env` |
| Version skew between parley and the extension | 2-5 | `hello` refuses a different protocol with a message; a new method meets `-32601` from an old parley and says so |
| History: a public repo would still carry `pkg/agentaccess` in git history | publication | Open question 8 |

## Tests per phase

| Phase | Tests |
|---|---|
| 1 | Unit: a move and a request with `--stage` and statefs.ai off print their line (beside `routing_test.go` and `readypass_test.go`); `status` and `config` golden lines. The probe tests (`profile_test.go:564`, `tokencache_test.go`, `agentaccess_test.go:151-218`) rewritten on `Channels`, and still failing the same way under the fence and a refused token |
| 2 | `pkg/ext` conformance table, in process and over stdio, for each new method. Null answers. `identity.assert` refuses an unlisted audience, the directory's audience and an actor the core would not act for. An extension built without the new ports still works |
| 3 | `persona_test.go`, `workflowstart_test.go`, `projectjoin_test.go`, `routing_test.go`, `readypass_test.go`, the presence tests and `gatecases_test.go` pass unchanged. A parity test: a fake statefs.ai (`httptest`) gets byte-identical requests through the bridge as through today's code. Every port's null answer under a stall past each budget. A nameless persona with text still shows |
| 4 | In the extension repo: the moved `agentaccess` tests, the parity test against core at its pinned tag, the stdio conformance table. The installer run under a temporary `HOME` |
| 5 | kind e2e: core with no extension never reaches statefs.ai, with or without `STATEFS_AI_APP` (B18). Migration: an old `config.json` and an old `profile.json` with `statefs_ai` load, give the notice, and capture still works; with the entry, every feature works against the fake. The guard test |
| 6 | Directory workflow source: only the creator's row counts, a later row replaces an earlier one, `gatecases.json` passes through it |

## What this doesn't do

- It doesn't change the rows. The board reads the same `post.*` rows.
- It doesn't move the board, work claims, objectives or the wake rule out
  of core.
- It doesn't add an edition build. There is one `parley` binary.
- It doesn't give statefs.io personas, workflows or granted channels in
  phases 1-5. Phase 6 proposes the workflow source.

## Open questions

Each has a recommended default.

1. **Transport.** A separate program over stdio, or an edition binary
   with the extension compiled in? *Default: stdio.* One binary for
   everyone, so the plugin launcher (which builds core from vendored
   source, `scripts/parley:77`), `parley update` and the installer need
   no edition logic. The cost is `identity.assert`.
2. **Repo and names.** *Default: a separate repo, binary
   `parley-statefs-ai`, extension name `statefs-ai`.*
3. **`workflow.gate`.** *Default: deprecate it; core asks `workflow.get`
   and applies design 08 itself.* Remove it at protocol version 2.
4. **How the extension signs in.** `identity.assert`, or let it read the
   identity file? *Default: `identity.assert`.* Key paths never cross, as
   PROTOCOL promises.
5. **Workflows on statefs.io (phase 6).** *Default: yes, after public: a
   `post.workflow` row in the channel, counted only from the channel's
   creator.* Who counts as the creator needs statefs's row stamp and
   namespace owner checked before it's built.
6. **The legacy default in the bridge.** Decided for 0.4.0: the default
   is removed (see the update at the top). A statefs.ai user sets
   `parley config --statefs-ai URL`.
7. **Rename `STATEFS_AI_*` and `~/.statefs-ai`.** *Default: variables
   after public with aliases; the directory never moves.*
8. **Git history at publication.** *Default: publish a fresh repo cut
   from main, as statefs did (a one-commit public repo).*
9. **Notice cadence.** *Default: every session start and every
   `parley status`, until the extension is installed or the `statefs_ai`
   setting is removed.*
