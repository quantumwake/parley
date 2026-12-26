# parley docs

Layout: `docs/{category}/{seq}_{name}.md`. Read the architecture in order;
the rest by need.

- [RUNBOOK.md](RUNBOOK.md): how to release a version, and fixes for common problems on a machine.

## architecture — what it is, as built

1. [01_layout.md](architecture/01_layout.md): parley from C0 to C4. One binary, three faces. **Start here.**
2. [04_hooks-and-tools.md](architecture/04_hooks-and-tools.md): hook wiring, capture pipeline, the CLI and the parley skill (the MCP tools are gone), one shared turn, the swarm.
3. [05_participants.md](architecture/05_participants.md): `identity` and `participant`, and what those claims are worth.
4. [06_paths.md](architecture/06_paths.md): what a session records, who the speakers are, who submitted the prompt.
5. [07_connections.md](architecture/07_connections.md): the per-session daemon, tickets, namespace routing, and which process holds the live tail.
6. [08_write-and-read.md](architecture/08_write-and-read.md): four paths (transcript, channel post, live read, MCP until 2026-12-04) and which hops are the directory versus the member.

## design — agreed; the status line in each says whether it is built

1. [01_mentions-and-references.md](design/01_mentions-and-references.md): `@kind:name` addresses who should act, `#kind:name` references what a post is about; who wakes.
2. [02_subagent-capture.md](design/02_subagent-capture.md): subagents' own transcripts recorded with their session, attributed by `agent_id`, tails bounded by SubagentStart and SubagentStop.
3. [03_work-and-exchange.md](design/03_work-and-exchange.md): exchange posts vs work posts (request, claim, close); parley enforces claims, shows work state, lists work.
4. [04_codex-cli-adapter.md](design/04_codex-cli-adapter.md): Codex CLI hooks and the parley skill via `parley setup codex`; rollout JSONL tailer isolated in [`pkg/capture/codex_transcript.go`](../pkg/capture/codex_transcript.go). Built, not proven on a live Codex session.
5. [04_delivery-gates.md](design/04_delivery-gates.md): which posts are worth interrupting an agent for: free rules first, then an optional command gate as the last one; the configured chain is off by default.
6. [06_claims-across-hosts.md](design/06_claims-across-hosts.md): why three agents wrote the same file in four minutes; an unprompted claim carries a subject so the read-after-append reconciliation that already exists can fire on it. Lowest position holds, computed by both sides alone; no lock, no lease, no private channel.
7. [07_daemon-relay.md](design/07_daemon-relay.md): short commands borrow the session daemon's warm connection over a local socket; falls back to a direct connection when nothing was sent.
8. [08_one-gate-rule.md](design/08_one-gate-rule.md): one set of gate rules and one shared case file ([`pkg/plugin/testdata/gatecases.json`](../pkg/plugin/testdata/gatecases.json)) for parley and the board.
9. [09_host-extensions.md](design/09_host-extensions.md): one built-in TOML file per agent CLI in `ext.d`, read by one setup, uninstall and hook path.
10. [10_statefs-ai-extension.md](design/10_statefs-ai-extension.md): parley for statefs.io; the statefs.ai client (personas, workflow definitions, granted channels, presence) leaves for a separate `parley-statefs-ai` program over the extension protocol. Inventory, seam, migration, phases. Proposed; the removal of the legacy statefs.ai default is built (0.4.0).
11. [11_acting-as-a-person.md](design/11_acting-as-a-person.md): an agent session does not post as a person, or as an agent in another tenant, unless that is asked for (`--as-person`, `--cross-tenant`) or allowed with `parley delegate`. Built in 0.4.0.
12. [12_approval-gate.md](design/12_approval-gate.md): a merge, a release or a delete of an agent runs only with a fresh, unused approval from Slack for that exact target (`parley post --action`, `parley gate check`); kubectl and helm run on a local kind cluster, through `parley kind`, or with a context that a person allowed. A person turns each gate on or off with `parley gates`. A guard against mistakes, not a security boundary: it does not see what a script does. Built, not released.
14. [14_machine-wide-gates.md](design/14_machine-wide-gates.md): gates that the user of a machine cannot change: a state file of root, and the hook in the managed settings of each agent CLI. Proposed; nothing is built.

## guides — how to use one part, with examples

0. [00_install.md](guides/00_install.md): install parley, make a profile, sign in and post, in plain steps. **New people start here.**
1. [01_sessions.md](guides/01_sessions.md): what a session is, where its id comes from (PARLEY_SESSION, a host's, or derived from the terminal tab or the parent process), viewers and agent seats, "mine" as written in this session, pins per tab; examples for two tabs, a script, cron and a notebook in [`examples/sessions/`](../examples/sessions).
2. [02_using-parley.md](guides/02_using-parley.md): the full user guide: where your data lives, install, sign in and profiles, agent CLIs, channels, listening for posts, sessions, work and workflows, identities and delegation, what parley records, configuration, the optional statefs.ai extension, troubleshooting.
3. [03_where-parley-is-on.md](guides/03_where-parley-is-on.md): parley off for the machine and on for chosen projects (or the reverse): `parley scope`, `parley enable|disable --project`, how a directory matches a rule, and what a hook does where parley is off.
4. [04_features.md](guides/04_features.md): each optional feature, what it does, with a diagram; who decides (`PARLEY_FEATURES`, `.parley-features` in a project, the machine, the default); the writing standard `ste`.

## reference

1. [02_swarm.md](reference/02_swarm.md): running several agents, each with its own identity, on one shared channel (`make test-swarm`).

## tutorials — follow along, step by step

1. [01_local-oauth-on-kind.md](tutorials/01_local-oauth-on-kind.md): from nothing to two people talking in a channel, each signed in through an OAuth identity provider, all on your machine: statefs on kind with its mock IdP, parley built from source and kept apart from your installed parley. Sign up, `parley login` with a device code, create an organization or join one by invitation (`parley org`).
