# Gates for the whole machine

**Status:** a proposal. Nothing of it is built.

**Problem.** `parley gates` keeps its answer in a file of the user, and each agent
CLI starts the gate from a settings file of the user. An agent runs as that user.
So it can write both files. The gate guards against mistakes, not against intent
([12_approval-gate.md](12_approval-gate.md)).

**Proposal.** An administrator can put two things where the user cannot write: the
state of the gates, and the hook of each agent CLI.

## 1. The state: a file that only root can write

| System | File |
|---|---|
| Linux | `/etc/parley/gates.json` |
| macOS | `/Library/Application Support/parley/gates.json` |

- It has the form of the user's file. A gate that it names has that state, and the
  user's file does not change it. A gate that it does not name stays the user's.
- parley uses it only when root owns the file and each directory above it, and
  no one else can write them. Else each gate is on, and the refusal says why.
- `parley gates` shows the file as the source. `parley gates on|off` says that the
  machine decides, and changes nothing.
- parley never writes it. It prints the content, and the person installs it with
  their own `sudo`.

## 2. The hook: the managed settings of each agent CLI

What the documentation of each one says, read on 2026-12-25. None of it is tested
here.

| CLI | Managed file | A hook there | Can it stop the user's own hooks |
|---|---|---|---|
| Claude Code | macOS `/Library/Application Support/ClaudeCode/managed-settings.json`, Linux `/etc/claude-code/managed-settings.json` | yes; the user's `disableAllHooks` does not turn it off | yes, `allowManagedHooksOnly` |
| Codex | `/etc/codex/requirements.toml` | yes; `[features].hooks = true` there keeps hooks on | yes, `allow_managed_hooks_only` |
| Cursor | macOS `/Library/Application Support/Cursor/hooks.json`, Linux `/etc/cursor/hooks.json` | yes; each source runs, and one `deny` wins | not found |
| Grok, in the terminal | `/etc/grok/requirements.toml` | not found: hooks are documented for the user and the project only | not found |

Sources: `code.claude.com/docs/en/managed-settings` and `/en/hooks`;
`learn.chatgpt.com/codex/enterprise/managed-configuration` and `/codex/hooks`;
`docs.grok.com/build/agents-window/hooks`, `/build/features/hooks` and
`/build/enterprise`.

- The addresses of Cursor's hook pages led to the page on `docs.grok.com`. The
  Cursor row is from there, and needs a test with Cursor.
- The Codex row needs a test too: the two pages do not name the same files.
- `allowManagedHooksOnly` also stops parley's own plugin hooks, which record a
  session and wake it. The managed file must then have those hooks also, or not
  use that setting.

## 3. The program must be out of reach too

A managed hook that starts `~/.local/bin/parley` starts a file that the user can
replace. So the hook must name a parley, and a `parley-gate` script, that root
owns. `parley upgrade` does not update that copy: the administrator does. An old
copy must keep to its own rules and must not read a newer state file as "off".

## What it does not do

- A script that calls GitHub or a cluster itself is not seen. The boundary is a
  ruleset on GitHub, and the rights of the credentials that the user has.
- A user who can use `sudo` with no password can change each of these files, and
  so can their agent.
- A CLI with no managed hook stays as it is now. `parley gates` must say so.

## Open questions

1. Is this for one person with their own machine, or for a company with many? The
   second needs packages for the management tools, not a printed file.
2. Can the machine's file allow a context, or only turn gates on?

## Tests before it ships

For each CLI, on macOS and on Linux: the managed hook refuses a gated command;
the user's settings, a project's settings and a flag do not turn it off; and a
file with the wrong owner turns each gate on.
