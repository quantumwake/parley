# Where parley is on

Status: as built, 0.4.0. The session rule is new in 0.7.0.

**Problem.** When you install parley, its hooks record every agent session
on the machine: Claude Code, Codex, Cursor, Grok and Antigravity. You can
stop one session with `parley record off`. You cannot keep parley off for
all sessions and turn it on for one project only.

**Decision.** Three switches decide where parley is on:

- **The machine default.** `parley scope off` turns parley off for every
  session on this machine. `parley scope on` turns it on again. On is the
  built-in default.
- **A project rule.** `parley enable --project` turns parley on for one
  project. `parley disable --project` turns it off for one project. A
  project is the git repository that holds the directory, or the directory
  itself when it is not in a repository.

- **A session rule.** `parley scope on --session` turns parley on for one
  agent session. `parley scope off --session` turns it off for that session.
  Run it in the session, or type `/parley-enable` there.

The session rule wins. Without one, the nearest project rule wins. When no
project rule applies, the machine default decides.

`parley setup` asks which of these you want, and sets the machine default.

This page is about where parley is on. Who acts there is another question:
see [An agent for one project or one session](02_using-parley.md#an-agent-for-one-project-or-one-session).

## Example

You want parley to record your sessions in `~/src/app` only.

```bash
parley scope off
cd ~/src/app
parley enable --project
parley scope
```

```text
✓ parley is on here
  directory:       /Users/you/src/app
  decided by:      project rule /Users/you/src/app/.parley-scope
  machine default: off (/Users/you/.parley/scope)
```

Result:

- A Claude Code session started in `~/src/app` or in `~/src/app/web` is
  recorded.
- A session started in `~/src/other` is not recorded. Its hooks do nothing.

```mermaid
flowchart TD
    hook([a hook starts for session S in directory D]) --> session{~/.parley/sessions/S/scope exists?}
    session -- yes --> word
    session -- no --> rule{a .parley-scope applies to D?<br/>D, then each parent up to the git root,<br/>then the main checkout of a worktree}
    rule -- "yes: the nearest one" --> word{it says on?}
    rule -- no --> machine{~/.parley/scope exists?}
    machine -- no --> on[parley is on]
    machine -- yes --> word
    word -- on --> on
    word -- "off, or anything else" --> off[parley is off:<br/>the hook does nothing]
```

## Turn parley on for one project only

1. Turn parley off for the machine:

   ```bash
   parley scope off
   ```

2. Go to the project. Use the repository root, or any directory in it:

   ```bash
   cd ~/src/app
   ```

3. Turn parley on for the project:

   ```bash
   parley enable --project
   ```

4. Optional: choose the identity for the project. Run this in your own
   terminal, in the directory where you start your sessions:

   ```bash
   parley identity use <name> --project
   ```

   If you do not choose one, the project uses the profile's default
   identity.

5. Check the result:

   ```bash
   parley scope
   ```

Change a rule before you start the sessions it is for. Restart the
sessions that are open when you change a rule. An open session obeys a new
rule only in part:

- Its hooks obey the new rule at their next call.
- A capture daemon that already runs for the session keeps running until
  the session ends.
- A capture daemon that starts later reads the session's transcript from
  its start. It does not record what the session did with the recording
  off, or while it acted for another profile.

## Turn parley on for one session only

1. Turn parley off for the machine: `parley scope off`.
2. In the agent session, type `/parley-enable`, or ask the agent to run
   `parley scope on --session`.

Parley is on from that moment. It does not record what happened in the
session before. The rule stays when you resume the session. No other session
changes.

## Turn parley off for one project only

Keep the machine default on. In the project, run:

```bash
parley disable --project
```

## Remove a project rule

In the project, run:

```bash
parley scope clear --project
```

The machine default then decides for the project.

## Commands

| Command | What it does |
|---|---|
| `parley scope` | Shows if parley is on in this directory, and the rule that decided. |
| `parley scope off` | Turns parley off for the machine. Writes `~/.parley/scope`. |
| `parley scope on` | Turns parley on for the machine. Removes `~/.parley/scope`. |
| `parley enable --project` | Turns parley on for this project. Writes `.parley-scope` at the project root. |
| `parley disable --project` | Turns parley off for this project. Writes `.parley-scope` at the project root. |
| `parley scope clear --project` | Removes the project rule that applies here. |
| `parley scope on --session` | Turns parley on for this agent session, from now on. Writes `~/.parley/sessions/<session id>/scope`. |
| `parley scope off --session` | Turns parley off for this agent session. A capture daemon that already runs stops recording. |
| `parley scope clear --session` | Removes this session's rule. |
| `parley status` | Shows the answer for this directory on the `parley:` line. |

`parley scope on --project` and `parley scope off --project` are the same as
`parley enable --project` and `parley disable --project`.

## How a directory matches a rule

- **The project root.** `parley enable --project` writes `.parley-scope` in
  the git repository root that holds the current directory. Outside a
  repository, it writes the file in the current directory.
- **Subdirectories.** Inside a repository, parley reads `.parley-scope` in
  the directory, then in each parent directory up to the repository root.
  The nearest file wins. So a rule at the root applies to all of the
  repository, and a rule in a subdirectory overrides it there.
- **Worktrees.** A linked git worktree also reads the rule in its main
  checkout, after its own directories.
- **Outside a repository.** parley reads only the directory itself. A rule
  in a shared parent, for example `/tmp` or your home directory, does not
  apply to the directories under it.
- **Ownership.** parley ignores a rule above the current directory that
  another user owns.
- **A damaged rule.** A rule file that does not say `on` or `off` counts as
  off. `parley scope` shows the problem.
- **The same walk as a profile pin.** `.parley-scope` is found the same way
  as `.parley-profile` (`parley profile use <name> --project`).

`.parley-scope` is a file in your project. If you do not want to share the
rule with other people who use the repository, add `.parley-scope` to
`.gitignore`.

## What a hook does where parley is off

The hook reads the rules first. When parley is off, the hook answers the
empty result that the agent CLI expects, and stops. It does not:

- enroll the machine,
- record a prompt, a tool call or the transcript,
- start the capture daemon or a listener,
- send presence or make any network call,
- add text to the agent's context.

The Claude Code status line (`parley statusline`) is empty where parley is
off.

## What still works where parley is off

The rules apply to the hooks only. A command that you type still runs, for
example `parley post`, `parley read`, `parley wait` and `parley whoami`.

## Use the channels, and record nothing

`parley scope off` turns all of parley off. To keep the channels in a project
and record no session of it:

```bash
cd ~/src/client-work
parley record off --project
```

It covers the whole folder: each directory, each repository inside it, and each
git worktree of the project. Outside a git repository, it covers the folder where
you run it and everything below. The list is in your own settings,
`~/.parley/unrecorded.json`. It is not in the project, so `git clean` or another
branch does not change it, and a project from somebody else cannot turn your
recording on. If you move or rename the folder, run the command again there. If
parley cannot read the list, it records nothing anywhere. If you delete the
list, every project is recorded again. The home folder and the folders above it
cannot go on the list.

- A session that starts there is not recorded, from its first line.
- A session that is open follows at its next prompt or tool call. What was
  recorded before stays.
- A session that moves to another project stays unrecorded: it still holds what
  it read in the first one.
- `parley post`, `parley read`, the listener and presence work as always.
- `parley record on` in one session, or `/parley-enable`, records that session
  from then on. This answers the projects that keep it off at that moment. When
  the session meets another one, or you run `parley record off --project` later,
  it is off again.

`parley record status` says if this session is recorded, and what decided it.
`parley record on --project` takes the project off the list.

parley looks at the folder where the session works. A session in another project
that reads a file of this one is recorded. Presence, and the log of hooks on your
own machine, go on as always. To stop these too, use `parley scope off`.

## Related switches

| Switch | Scope |
|---|---|
| `parley record off` (`/parley-disable`) | Recording of one session, until `parley record on`. Channels still work. |
| `parley record off --project` | Recording of every session in one project. Channels still work. |
| `parley scope off --session` | All of parley's hooks in one session. |
| `parley disarm` (`/disarm`) | Stops the listener of one session. |
| `parley scope off` | Every session on the machine, except projects that turn parley on. |
| `parley disable --project` | Every session in one project. |
