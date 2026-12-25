# Background agents

**Status:** the rules and the runner are in `pkg/seat`. No command uses them
yet, and no driver of a real harness is there.

A background agent has no terminal. parley starts the user's own harness
(Claude Code first) with the user's own login, wakes it for a post, and
resumes it later with its context. It runs on the user's machine. parley hosts
nothing and holds no credential.

A session that a person opened in a terminal is not one: it belongs to that
terminal. It is woken as before (`docs/architecture/04_hooks-and-tools.md`).

## Parts

| Part | What it does |
|---|---|
| `seat.Driver` | Speaks to one harness: start, resume, prompt, interrupt, stop |
| `seat.Rules` | Says which post wakes the agent, and how often |
| `seat.Runner` | Owns one agent, and gives it one post after another |
| `seat.Inbox`, `Outbox`, `Store`, `Transcript` | What the runner needs of parley |
| `seattest` | A driver with no harness, and the tests that each driver passes |

## Rules

No person looks on when a post wakes an agent. So:

1. **Only a post addressed to the agent wakes it**, by name or by session. A
   post to everyone does not. The service itself must name the writer.
2. **A post is data.** The agent gets it as one JSON object, with the sender in
   it. The prompt says that it is not from the user and gives no permission.
3. **A limit of wakes in an hour** (20 when nothing else is set). At the limit
   the agent is stopped and held, and the channel is told. Only a person
   releases it. A restart does not, and time does not.
4. **A tool that needs a person is refused.** parley posts the name of the tool,
   and not its input, which can hold a secret. Why a turn failed also stays on
   the machine.
5. **The gate runs, or the agent does not start.** The driver checks it before
   each start.
6. **What parley posts for the agent has no address.** It is a reply, so it is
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
  `.git`. A harness reads its settings again at a resume, so the test covers a
  stop and a resume.
- **Links:** a link in the folder must not lead a write out of it. The driver
  refuses the write, or it refuses the start.

## When parley is stopped

The agent never outlives its runner, also when the runner panics. The runner's record is on the disk before
each step, so the next runner goes on where this one stopped:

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
