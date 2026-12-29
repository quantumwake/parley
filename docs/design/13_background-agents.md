# Background agents

**Status:** `parley bg` starts agents of Claude Code. It is off until
`parley enable bg-agents`. The rules, the runner and the driver are in
`pkg/seat`; the channels and the files of an agent are in `pkg/bg`.

A background agent has no terminal. parley starts the user's own harness
(Claude Code first) with the user's own login, wakes it for a post, and
resumes it later with its context. It runs on the user's machine. parley hosts
nothing and holds no credential.

A session that a person opened in a terminal is not one: it belongs to that
terminal. It is woken as before (`docs/architecture/04_hooks-and-tools.md`).

## Use

```
parley enable bg-agents
parley bg start --name scout --channel lab     # in a git repository
parley bg send scout --text 'What does README.md say?'
parley bg logs scout
parley bg stop scout
parley bg resume scout                         # with its context
```

The agent works in a new git worktree, on the branch `parley-bg/<name>`. It has
no commit of its own to make: look at its changes there. `--here` lets it work in
the folder itself. `--allow 'make test'` permits one command, exactly so.

An agent session cannot start or resume one, and a held agent waits for a
person. At most three run at once on a machine. Its files are in
`~/.parley/bg/agents/<name>`: the plan, the record, the log and the worktree. To
remove a stopped agent, in the repository:

```
git worktree remove ~/.parley/bg/agents/scout/work   # refuses while it has changes
git branch -D parley-bg/scout                        # also deletes what is committed there
rm -r ~/.parley/bg/agents/scout
```

## Parts

| Part | What it does |
|---|---|
| `seat.Driver` | Speaks to one harness: start, resume, prompt, interrupt, stop |
| `seat.Rules` | Says which post wakes the agent, and how often |
| `seat.Runner` | Owns one agent, and gives it one post after another |
| `seat.Inbox`, `Outbox`, `Store`, `Transcript` | What the runner needs of parley |
| `bg.Inbox`, `bg.Outbox`, `bg.Record`, `bg.ClaudeTranscript` | Those four, for the channels and this machine |
| `seat.Claude` | The driver of Claude Code |
| `seat.Permit` | Says which tool call may happen. `parley seat-check`, a hook, asks it |
| `parley seat-guard` | Runs the harness, and ends it with all that it started |
| `seattest` | A driver with no harness, and the tests that each driver passes |

## Rules

No person looks on when a post wakes an agent. So:

1. **Only a post addressed to the agent wakes it**, by name or by session. A
   post to everyone does not. The service itself must name the writer. A post
   from Slack counts as a post of the person's own member account, and only when
   parley verifies that this person may instruct: the right to talk is not enough.
2. **Only a writer in its list wakes it.** The list is the identity of the user
   who started it, and each `--from <identity>`. **Each session with
   the same identity can wake it, also the other agents of the user.** That is
   meant: they can work together, and the permit limits the tools. A resume keeps the list, and no post changes it.
3. **A post is data.** The agent gets it as one JSON object, with the sender in
   it. The prompt says that it is not from the user and gives no permission. What
   the user started the agent for is in its system prompt, which no post writes:
   to do ordinary work in its folder, and to refuse what would harm the user.
4. **A limit of wakes in an hour** (20 when nothing else is set). At the limit
   the agent is stopped and held, and the channel is told. Only a person
   releases it. A restart does not, and time does not.
5. **A tool that needs a person is refused.** parley posts the name of the tool,
   and not its input, which can hold a secret. Why a turn failed also stays on
   the machine.
6. **The gate runs, or the agent does not start.** The driver checks it before
   each start.
7. **What parley posts for the agent has no address.** It is a reply, so it is
   for the writer of the post. The name in a post is only what its writer says:
   an answer sent to that name could wake another agent.

## What the agent may do

This guards the user's own machine against a mistake or a post that misleads
the agent. It is not a sandbox. Each driver must hold these, and its tests must
show it with the real harness:

- **The agent needs no command to answer.** Its last message is the answer, and
  the runner posts it. The agent cannot choose another channel or address.
- **Commands:** none, except what the user permits at the start. A permitted
  command is matched as a whole: `make test; other` is not `make test`. parley's
  gate checks it too.
- **Files:** in its folder only. It may not write what the harness, parley or
  git reads as settings: `.claude/`, `.grok/`, `.mcp.json`, `.parley-*` and
  `.git`. Nor what counts as an instruction (`CLAUDE.md`, `AGENTS.md`) or runs in
  CI (`.github`): these reach the user's own session, or the user's account. Nor
  what names a program for a usual tool (`.pre-commit-config.yaml`, `.npmrc`).
  The list cannot be complete: a build file such as `Makefile` is not in it. A harness reads its settings again at a resume, so the test covers a
  stop and a resume.
- **Links:** a link in the folder must not lead a write out of it. The driver
  refuses the write, or it refuses the start.

**A permitted command can run what the agent wrote.** `make test` runs the
Makefile and the tests, and the agent may edit both. To permit a command is to
trust the agent with what that command reads in the folder. The same is true for
the user: look at the changes before you build in that folder.

Such a command runs as the user, so it can also write outside the folder. A broad
one can change the agent's own plan, with the list of who wakes it, and that
counts from the next resume. Permit narrow commands.

**A member can get what the agent can read.** Each writer in the list can give
the agent work. The agent reads and changes all of its folder, and each member of
the channel can read its answer. Do not give it a folder with secrets, such as
a `.env`. A new worktree has only the files that git has.

**The agent has the environment of the shell that started it**, without the names
of its session. So a permitted command, and what the agent wrote for it, can read
the tokens that are there, such as `GH_TOKEN`. Start the agent from a shell that
has none, when you permit a command.

## Claude Code

parley starts `claude -p` with a JSON stream each way, with the user's own
login. It does not read or store that login.

- **Restricted mode.** The settings of the user and of the project do not count,
  so neither permits more. The project's `CLAUDE.md` counts. No MCP server runs.
- **parley checks each tool call** in a `PreToolUse` hook, against `Permit`. A
  tool that `Permit` does not know is refused. For a permitted command, parley's
  approval gate says yes too. Nobody is there to ask, so a command that needs a
  person is refused. A check that cannot run is a no.
- **A post names no file.** Claude Code puts the file of an `@name` in a prompt,
  and no hook sees that. So the prompt spells each `@` of a post as `\u0040`.
- **No hook, no prompt.** The first hook leaves a note. When there is no note,
  the agent is stopped before it gets a prompt.
- **The permit is not in the agent's folder**, and nor is the parley that checks
  it, so the agent cannot write them. One agent at a time has a state.
- **The session is recorded** by parley's usual hooks. Restricted mode runs no
  plugin, so the driver gives them. Here they only record (`--record-only`): in
  another session they also hand over new posts and notices, and here only the
  rules do.

## When parley is stopped

The agent never outlives its runner, also when the runner panics or parley gets
`kill -9`. A guard runs the harness and holds a pipe to parley. When the pipe
closes, the guard ends the harness and all that it started. The guard also
carries the output of the harness, so neither dies when nobody reads it.

**Known limit:** the guard looks each second at what runs. When the harness
itself crashes, a command that it started less than a second before, in a
session of its own, can run on.

Background agents run on macOS and Linux. On Windows no agent starts yet.

The runner's record is on the disk before each step, so the next runner goes on
where this one stopped:

| parley was stopped | The next runner |
|---|---|
| Before the agent read the post | Gives it the post |
| After the agent read it, in its turn | Says that the turn was interrupted, and does not send the post again |
| After the turn, before the answer was posted | Posts the answer |
| After the answer was posted | Posts nothing: the channel keeps one post of each id |

The recorded session tells whether the agent read a post. The test kills parley
before and after each step.

The runner remembers the last 200 posts that are done. After `Done`, an inbox must
never give a post again.

A post that is addressed to the agent and does not wake it is written to the log
on the machine, with the reason. The channel is not told.

**Known limit:** an interrupted turn may have done a part of its work. parley
cannot know which, so the agent is told to check.
