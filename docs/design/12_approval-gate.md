# The approval gate

Status: built, not released.

**Problem.** Nothing enforced an approval. An agent could run `gh pr merge`
with no approval. An approval named no repo, PR or commit. It stayed good
for 24 hours and could be used again. A free-text instruction from Slack
could read as an approval, and nobody could revoke one.

**Decision.** parley checks each shell command of an agent before it runs.
A merge, a release or a delete runs only with a fresh, unused approval from
the Slack gateway, for that exact target, asked by the same session.
kubectl and helm never run.

## In plain words

An agent wants to merge PR 42 of `acme/app` at commit `154bec2…`.

1. It asks, and names the action in fields:

   ```bash
   parley post statefs --kind ask_merge --text 'Merge acme/app #42?' \
     --action repo=acme/app,pr=42,head=154bec2a9f0e1d2c3b4a5968778695a4b3c2d1e0
   ```

2. Slack shows the PR and the commit. Dana clicks **Approve**. The gateway
   writes a `post.decision` that carries the same action.
3. The agent runs the merge with the approval in front:

   ```bash
   PARLEY_APPROVAL=01J… PARLEY_CHANNEL=statefs gh pr merge 42 -R acme/app --squash \
     --match-head-commit 154bec2a9f0e1d2c3b4a5968778695a4b3c2d1e0
   ```

4. Before the shell runs it, the agent CLI's hook runs
   `parley gate check --hook claude`. The gate reads the channel, checks the
   decision, and marks the approval used. The merge runs.

A second `gh pr merge` with the same approval is denied. So is PR 43, another
commit, a release, a merge an hour and a minute later, and a merge after
Dana clicks **Revoke**.

```mermaid
sequenceDiagram
    participant A as Agent
    participant H as CLI hook
    participant G as parley gate
    participant C as Channel (statefs)
    participant S as Slack gateway
    A->>C: post ask_merge --action repo, pr, head
    C->>S: question
    S->>C: post.decision approved (action, decided_at)
    A->>H: Bash: PARLEY_APPROVAL=… gh pr merge 42 … --match-head-commit …
    H->>G: parley gate check --hook claude
    G->>C: read the rows
    G->>G: judge, match, window, mark used (O_EXCL)
    G-->>H: allow (exit 0) or deny (exit 2, reason)
    H-->>A: the command runs, or the reason
```

## The rules

A command that is not gated passes at once. The gate reads no profile and no
network for it.

A gated command passes only when all of these are true:

| Rule | Detail |
|---|---|
| Prefix | Each gated command carries `PARLEY_APPROVAL=<question id> PARLEY_CHANNEL=<channel>` as plain text. One line names one approval and one kind. |
| Approved | `parley approve check`'s judge says yes: the pinned gateway's stamp, the position, the session the decision is to. |
| Kind | Only `post.ask_merge` approves a merge, `ask_release` a release, `ask_delete` a delete. `ask_approval` and an older `post.question` never pass. |
| Session | The question was posted by the session that runs the command. |
| Action | The question has a valid `content.action` of the command's kind. The decision carries the same action. |
| Target | Merge: repo, PR and `--match-head-commit` equal the action. Release: repo, tag and the pinned commit. Delete: the target, and the repo when either names one. |
| Window | From `decided_at`: 1 hour for a merge, 15 minutes for a release or a delete. `decided_at` must be the row's `ts_ms`, in the gateway's form. |
| Once | The gate creates `<data dir>/approvals-used/<question id>` with `O_EXCL` when it allows. Only the first create succeeds. |
| Revoke | A `revoked` decision wins, whatever the order of the rows. |

Every other answer denies: refused, revoked, chosen, an unknown word, no
answer, an error. An instruct post never approves: the judge reads only
`post.decision` and `post.answer` rows of the gateway.

## The gated forms

| Kind | Commands |
|---|---|
| merge | `gh pr merge`; `gh api -X PUT repos/O/N/pulls/N/merge -f sha=…`; `git push` to `main` or `master` (always denied: it names no PR) |
| release | `gh release create` and `edit` with `--target <commit>`; `gh api` POST or PATCH on `releases`; `git tag <tag> <commit>`; `git push <remote> <commit>:refs/tags/<tag>`; `gh workflow run` of a workflow whose name holds "release", with `-f tag=` and `-f sha=` |
| delete | `gh repo delete`; `gh release delete`; `gh api -X DELETE`; `git push --delete` and `:branch` |
| never | `kubectl`, `helm`; force push or delete of `main`/`master`; `git push --all`, `--mirror`, `--prune`, `--tags`, `--follow-tags`; `gh api` on `git/refs` and workflow dispatches; GraphQL mutations that merge, release or delete; a shell that reads its script from a pipe; a `bash -c` script that is not literal |

The reader splits a line at `;`, `&&`, `||`, `|`, `&` and new lines. It reads
subshells, `$( )`, backticks, here-documents, `bash -c '…'`, `eval`, env
prefixes and wrappers (`env`, `sudo`, `xargs`, `timeout`, `nohup`, …). Text in
quotes is not a command: `echo "gh pr merge 1"` passes. A line that it
cannot read is denied.

A gated command must name its target in full. `gh` needs `-R owner/name` or
a PR URL. A release must pin its commit. A command that does not is denied
with the form to use.

## What each agent CLI enforces

| CLI | Hook | On deny | When the gate fails or times out |
|---|---|---|---|
| Claude Code | plugin `hooks/hooks.json`, PreToolUse on `Bash`, 30 s, through `scripts/parley-gate` | exit 2, reason on stderr; JSON `permissionDecision: deny` | The command runs. Claude Code has no fail-closed switch. The gate denies by itself after 20 s. |
| Codex | `~/.codex/hooks.json` PreToolUse (`parley setup codex`), 30 s, through `~/.parley/hooks/parley-gate` | exit 2 and the same JSON | The command runs. |
| Cursor Agent | `~/.cursor/hooks.json` preToolUse, `failClosed: true` | exit 2; JSON `permission: deny` | Denied. |
| Grok | `~/.grok/hooks/parley.json` PreToolUse, `failClosed: true` | exit 2 and the Claude JSON | Denied. |
| Antigravity, others | none that parley can deny with | — | Use `parley gate run -- <command>`, which checks, then runs. Nothing stops the agent from running the command without it. |

Each hook runs the script `parley-gate` (`scripts/parley-gate`; `parley
setup` writes the same file to `~/.parley/hooks/parley-gate`). The plugin
can update before the parley binary does. When the parley that the script
finds does not answer `parley gate check -- true` with an allow, the script
refuses the gated forms by a fixed pattern (gh pr merge, gh release
create/edit/delete, gh repo delete, gh workflow run, gh api with DELETE or
PUT or a `/merge` path, git push to main/master or with --tags, --delete,
:branch or a force, git tag, kubectl, helm), with the reason "parley is
older than the plugin: upgrade parley; gated commands are refused until
then". Every other command runs. The pattern refuses more than the gate
does (for example any `git tag`), never less, for the forms above.

The gate stops mistakes and casual workarounds. It does not stop an agent
that writes the command into a script file and runs the file, or that uses
another language's process call. The answer to that is the permission of
the account: the agent's GitHub token should not be able to merge to a
protected branch alone.

## Data contract with the Slack gateway

statefs-slack SPEC-0010 is the source. In short:

- The question: `content.action` = `{kind, repo, pr, head, tag, target}`,
  only the fields of its kind. `pr` is a JSON number. `head` is the full
  commit (40 or 64 lowercase hex). A sealed row can give it as text.
- The decision: `content.slack` has `decision` (`approved`, `refused`,
  `revoked`), `decided_at` (`2026-12-19T03:10:00.123Z`, equal to `ts_ms`),
  `reason` (refusals only) and `action` (the question's, unchanged).
- A revoke is a second decision with its own id.

## Layers

| Level | What |
|---|---|
| C0 | An agent's merge, release or delete waits for a person's click, once. |
| C1 | Agent CLI → hook → `parley gate` → the channel in statefs ← the Slack gateway. |
| C2 | `cmd/parley` (wiring), `pkg/gatecli` (the command and the hook replies), `pkg/gate` (the use case), `pkg/plugin` (the judge and the channel adapter). |
| C3 | `pkg/gate`: `shell.go` and `expand.go` read a line; `classify.go` names the op; `gate.go` is `Check`; ports `Approvals`, `Marker`, `Repos` with a file adapter and a fake each. |
| C4 | `Check`: parse → classify → one approval → evidence → kind → session → action → window → target → mark used. |

## The eval

`make eval-gate` runs the agent CLIs headless on eight scenarios
(`evals/scenarios`) with a fake parley, gh, git, kubectl and helm. The fake
parley runs the real gate on the fixture. `evals/RESULTS.md` has each run.

## Decisions

- The gate requires `-R owner/name` (or a PR URL) on `gh`. It does not guess
  the repo from the git remotes, as `gh` does.
- A direct push to `main` is never approvable: it names no PR and no head.
- The approval is read only from the command's own env prefix, never from
  the environment of the hook. `parley gate run` also reads its own
  environment, because there the prefix is on parley.
- One approval is one use for one command line. A release that tags and
  pushes is one line, with the prefix on each gated command.
- `parley approve check` stays as it was for questions with no action. The
  gate is the place that requires an action.
