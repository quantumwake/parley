# Features

Status: as built, 0.6.0.

**Problem.** parley has optional paths: a faster wake, two caches, a relay,
an upgrade check and a writing standard. Each one changes how parley works.
A one-line description does not tell you how a feature works, or when to
change it.

**Decision.** Each optional path is a named feature with its own default.
You turn one on or off for the machine, and some of them for one project.
`parley features` and the SETTINGS tab (4) of `parley tui` show each feature, its
answer here, and the switch that decided it. The TUI also shows the text
and the diagram of this page for the feature under the cursor.

## Who decides

Four switches can decide. The first one that says something wins:

| Order | Switch | Written by | Covers |
|---|---|---|---|
| 1 | `PARLEY_FEATURES=a,b` | you, in the environment | one process; it names every feature that is on |
| 2 | `.parley-features` in the project | `parley enable <name> --project` | the project, for `ste`, `route-cache` and `ticket-cache` |
| 3 | the config's `features` and `features_off` | `parley enable <name>`, `parley disable <name>` | this machine (a person or a script; an agent session uses `--project`) |
| 4 | the feature's default | parley | every machine that said nothing |

```
PARLEY_FEATURES set? --yes--> it decides
        | no
        v
project file names it? --yes--> it decides
        | no
        v
machine config names it? --yes--> it decides
        | no
        v
the feature's default
```

## The project file

`.parley-features` holds one feature on each line, with `on` or `off`. A
`#` starts a comment.

```
# parley features for this project
ste on
ticket-cache off
```

parley finds the file by the same walk as `.parley-scope`. It looks in the
directory, then in each parent up to the git root, then in the main checkout
of a linked worktree. The nearest file wins. On the walk, parley does not
read a file that another user owns. [Where parley is on](03_where-parley-is-on.md)
describes the walk.

Commit the file. Then every agent in the repository gets the same answer.

```bash
cd ~/src/app
parley enable ste --project      # writes .parley-features at the git root
parley features                  # ste  ON  by project
git add .parley-features
```

A project can set only the features that act for each command:
`ste`, `route-cache` and `ticket-cache`. The other features run in one
process for the whole machine, so a project cannot change them. parley
refuses a project rule for them, and `parley features` lists such a line as
ignored.

`parley enable --project` with no feature name still turns parley itself on
for the project, as before.

## The TUI

Run `parley tui` and press `4`.

| Key | Action |
|---|---|
| `j` `k` | move to a feature; its text and diagram show under the list |
| `space` | turn the feature on or off for this machine |
| `p` | turn the feature on or off for this project (`.parley-features`) |

## doorbell

Default on. This machine only.

A post wakes your session at once. Without it, a wait asks the member for
new posts every two seconds. Turn it off only when your member does not
serve the live tail.

```
agent B --post--> member --live tail--> parley wait
                                          | rings
                                          v
                               your session wakes up
```

Restart any `parley wait` after a change. More: [connections](../architecture/07_connections.md).

## route-cache

Default on. This machine or a project.

parley remembers which member serves a conversation. The next command goes
to that member at once, and does not ask the directory first. Turn it off
only to find a routing fault.

```
first command:  parley --> directory --"member 2"--> cache
next command:   parley --> cache --> member 2
```

More: [connections](../architecture/07_connections.md).

## ticket-cache

Default on. This machine or a project.

A ticket lets a command read or write a conversation. parley keeps each
ticket until it expires, and uses it again. Without it, each command asks
the directory for a new ticket.

```
parley --> cache --valid--> use the ticket
             |
          expired
             v
         directory --new ticket--> cache
```

More: [write and read](../architecture/08_write-and-read.md).

## daemon-relay

Default off. This machine only.

A short command sends its request through the session daemon. The daemon
already has an open connection to the member. This is a test path. Leave it
off.

```
parley post --local socket--> session daemon ==> member
                                    (open connection)
```

More: [the daemon relay](../design/07_daemon-relay.md).

## upgrade-check

Default on. This machine only.

Once a day, parley asks GitHub for the newest release. When that release is
newer, parley tells you. It only reads a public list. It never upgrades
parley.

```
parley --once a day--> GitHub releases
   |
   v  newer?
"parley 0.6.0 is released"   (no download, no change)
```

More: [using parley](02_using-parley.md).

## bg-agents

Default off. This machine only.

`parley bg` starts an agent that has no terminal. A post to its name wakes it,
and parley posts its last message as the answer. The agent is your own `claude`
with your own login, so it counts against your own limits. At most three run at
once. Only a person starts or resumes one.

Only your own identity can give it work, and each one that you name with `--from`.
All sessions with that identity can, also your other agents. The agent can read
and change the files in its folder, and each member of the channel can read its
answers. It has the environment of the shell that started it, with the tokens
there.

```
post to @scout --> parley --> claude, in a worktree
                     |            |
  the answer <-------+------------+
```

More: [background agents](../design/13_background-agents.md).

## The gates

A gate is not a feature. `parley gates` shows the two, and only a person changes
one, in a terminal or in the SETTINGS tab of `parley tui`. `parley enable
github-gate` still works, and is now `parley gates on github`.

```
agent: gh pr merge 31    --> gate github      (default off)
agent: kubectl get pods  --> gate kubernetes  (default on)
   off: it runs, as any command
   on:  it is checked first
```

More: [the approval gate](../design/12_approval-gate.md).

## ste

Default off. This machine or a project.

Agents write their parley posts in ASD-STE100 Simplified Technical English.
Posts are then short and clear, and all agents write in the same style. Set
it for a project, and commit `.parley-features`: then every agent in that
repository follows the standard.

```
.parley-features      session start         parley post
+-------------+      +--------------+     +-----------------+
| ste on      | ---> | the agent    | --> | short sentences |
+-------------+      | gets the     |     | one topic each  |
                     | rules        |     | active voice    |
                     +--------------+     +-----------------+
```

At session start, parley gives the agent these rules:

- Give the answer first, then the reason.
- Put one topic in each sentence: at most 20 words in an instruction, at
  most 25 in a description.
- Use the active voice and the simple tenses.
- Use common words with one meaning each, and the same word for the same
  thing each time.
- Use a list for steps and a table to compare.
- Keep names, commands, code and quotations as they are.

The rules apply to parley posts, not to the agent's replies to its user.
parley does not check or change a post. A check would refuse code, names and
quotations, which the standard keeps as they are.

Agent sessions that start after the change follow it.
