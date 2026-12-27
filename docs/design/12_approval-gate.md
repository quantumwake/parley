# The approval gate

Status: released since 0.7.0. The question at the terminal is in 0.9.0.

**Problem.** Nothing checked an approval. An agent could run `gh pr merge`
with no approval. An approval named no repo, PR or commit. It stayed good
for 24 hours and could be used again. A free-text instruction from Slack
could read as an approval, and nobody could revoke one.

**Decision.** parley checks each shell command of an agent before it runs.
A merge, a release or a delete runs only after a person said yes to that exact
step: at the terminal, in the question of the agent CLI, or in Slack, with a
fresh, unused approval that the same session asked for.
kubectl and helm do not run, except through `parley kind` on a local kind
cluster, or with a context that a person allowed. A person can turn each gate
off (see "The switch of each gate").

**The hook is a guard against mistakes, not a security boundary.** An agent
that writes a merge into a script file, or calls the GitHub API from Python,
is not stopped by it. The boundary is on GitHub: see "Phase 2" below.

## In plain words

An agent wants to merge PR 42 of `acme/app` at commit `154bec2…`.

**The person is at the terminal** (Claude Code and Grok). The agent runs
`gh pr merge 42 -R acme/app --merge --match-head-commit 154bec2…`. The gate
checks on GitHub that the PR is open and at that commit, and the CLI asks:
*"parley gate asks you: Merge PR 42 of acme/app into main, at commit
154bec2…?"* Yes runs this command one time. No stops it.

**The person is away, or the CLI does not ask.** The approval comes from Slack:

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
    G->>C: post status, content.used_approval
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
| Target | Merge: repo, PR and `--match-head-commit` equal the action. Release: repo, tag and the pinned commit. Delete: the target, and the repo when either names one (see "The target of a delete"). |
| Window | From `decided_at`: 1 hour for a merge, 15 minutes for a release or a delete. `decided_at` must be the row's `ts_ms`, in the gateway's form. The gate accepts a decision dated up to 5 minutes in the future (clock skew), so the longest window is 65 minutes for a merge and 20 minutes for a release or a delete. |
| Once | When it allows, the gate claims `<data dir>/approvals-used/<question id>` with `O_EXCL` (two checks at once: one wins), then posts a status with `content.used_approval` to the channel. A record in the channel denies, so deleting the file does not make the approval new. |
| Revoke | A `revoked` decision wins, whatever the order of the rows. |

Every other answer denies: refused, revoked, chosen, an unknown word, no
answer, an error. An instruct post never approves: the judge reads only
`post.decision` and `post.answer` rows of the gateway.

## The question at the terminal

The hook answers `ask`, and the CLI shows its own prompt. parley stores nothing,
so there is no approval that an agent can write or use again.

- **The CLI must be known to ask.** A CLI that does not know `ask` runs the
  command. So the gate looks at the input of the hook, not at the name in the
  hook command: Codex loads the hooks of a Claude plugin too. Every other CLI,
  and every other mode, gets the refusal.
- **The text comes from the command and from GitHub**, and never from the agent:
  no title, no body, and no name with a space in it.
- **GitHub must agree first.** For a merge the PR is open and its head is the
  commit in the command. For a release the repo has the commit, and the tag is
  new or at that commit. For a delete of a branch the branch exists and is not the
  main one. For a rerun the question shows the workflow, the branch and the commit. If not, or if GitHub does not answer, the gate
  refuses and does not ask.
- **One step on its line.** A yes counts for the whole line, so the line holds
  nothing else but a `cd` before the step, and behind it `tail`, `head`, `cat`,
  `echo` or `true`, with no file: `… 2>&1 | tail -5`. No second step, no loop, no
  `watch`, no `$(…)`.
- **`PARLEY_APPROVAL` in front** means the way through Slack, as before.

| CLI | Asks | Where from |
|---|---|---|
| Claude Code | in the modes default, acceptEdits, plan and auto. Not with skipped permissions or dontAsk | its documents; with `-p` and nobody there the command does not run (tested with 2.1.353) |
| Grok | in each mode | its guide: only a person answers the prompt of a hook |
| Cursor | no | it asks only from `beforeShellExecution`, which parley does not use yet |
| Codex | no | `ask` is not supported there: the command runs |

Limits:

- The owner's own settings can answer in place of the person in Claude Code: an
  installed mod, a `PermissionRequest` hook, `--permission-prompt-tool`, or a
  program that runs Claude Code through the SDK. A saved "always allow" rule does
  not: with such a rule and nobody there, the command did not run (2.1.353).
- A delete or a close names no commit: a branch can get a new commit after the
  question.
- A CLI of the future that sends the input of Claude Code and ignores `ask` would run
  the command. Test each new CLI before a release.

### A force push

It asks only when the command names the branch and both commits, because the
question shows them and git refuses the push when the branch moved:

```bash
git push --force-with-lease=<branch>:<old commit> origin <new commit>:refs/heads/<branch>
```

`-f`, `--force`, a lease with no commit and a `+` in front of the refspec do not
say what they remove, so the gate refuses them. There is no approval in Slack for a
force push: a CLI that does not ask refuses it.

### A run that starts again

`gh run rerun <n> -R O/N` asks, with or without `--failed`: a run can release or
deploy. There is no approval in Slack for it.

### Never, also with a yes

- a delete of a repo, of its main branch, or of a tag; `git push --delete <name>`
  is refused when GitHub has no branch of that name;
- a delete of the protection of a branch or a tag, or of a ruleset;
- a push to `main` or `master`, or to a branch that can start a release: `release`,
  `release/…`, `release-1…` or `v1…`; a force push to one of them, to the main
  branch of the repo or to a tag;
- `kubectl` and `helm`, but for `parley kind` and a context that a person allowed.

## The switch of each gate

There are two gates. A person turns each one on or off for the machine, and
nothing else does:

| Gate | Tools | Default |
|---|---|---|
| `github` | gh, git, hub, and HTTP calls to GitHub | off |
| `kubernetes` | kubectl, helm | on |

```bash
parley gates                                       # each gate, its state, and what set it
parley gates on github
parley gates off kubernetes
parley gates allow kubernetes --context <name>     # on, but this context runs
```

- **Off is off.** The tools of that gate run as any other program, also inside
  another program. With both gates off, the gate refuses nothing, also no line
  that it cannot read.
- With one gate on, a command name that is not a literal word is refused: it can
  be a tool of that gate.
- **A gated program keeps its name.** While its gate is on, a gated program
  under another name is refused.
- Some lines are refused that would do no harm: the gate reads the words of a line,
  and it cannot tell each time what is only text.
- An alias that your own shell file sets is not on the line, so the gate cannot see
  it. A script file is the same.
- git and gh can start other programs. The gate reads more of the commands that git
  starts, but not each one.
- **It counts from the next command.** The hook reads the state each time.
- **A refusal names the gate** and the command that a person runs to change it.
- `on` and `off` clear the list of contexts, and say which ones. `allow` adds to it.

The state is in `gates.json` in the home of parley (`~/.parley`). It is not a
feature, and no profile has its own:

- `PARLEY_FEATURES` can turn the github gate on. It cannot turn a gate off.
- A project file cannot name a gate.
- With another `HOME` or `PARLEY_HOME`, parley also reads `gates.json` in the home
  of the account, and the stricter answer wins.
- A file that cannot be read turns each gate on, and the refusal says so.
- An agent session cannot change a gate, as with `parley enable`.
- Until `parley gates on|off github` ran once, the github gate has the state that
  `parley enable github-gate` gave to the profile in use. So another profile or
  another `HOME` can give another state until then. Run one of the two one time.
  The old command still works, writes the new file, and says the new command.

This is a guard against mistakes. A program of the same user can write the file.

### A context that a person allowed

With a list of contexts, kubectl and helm run only when the command names one of
them, as the first word after the program:

```bash
kubectl --context dev get pods
helm --kube-context dev list
```

Later on the line, a context can be the value of another flag, and the command
then goes to the default cluster. So the gate refuses it there. It also refuses:

- another context, or a second one;
- a flag that chooses the cluster or the identity: `--kubeconfig`, `--server`,
  `-s`, `--token`, `--cluster`, `--user`, `--as` and the like, and helm's
  `--kube-…`;
- a variable or a wildcard among the words, but after the `--` of `kubectl exec`;
- a line that sets a variable before the command, or reads a file with settings
  (`source .env`), and the words `KUBE…`, `HELM_…`, `sudo`, `su` and `alias` anywhere
  on the line, also as plain text. Run the command on a line of its own;
- a word that is not a command of kubectl or helm itself: it starts a plugin, which
  is another program;
- `kubectl config`, but for `get-contexts` and `current-context`; `helm plugin`;
  `--post-renderer`.

The name is looked up in the kubeconfig that the session has. The gate does not
see a `KUBECONFIG` that was set before the session started, nor a file that
another program changed. Give a production cluster a name that nobody mixes up.

## What may run: an allow-list

This section is for a gate that is on.

The gate reads every command of a line: the commands of `;`, `&&`, `|`,
subshells, `$( )`, backticks, here-documents, `bash -c`, `eval`, `trap`,
`find -exec`, and the wrappers `env`, `sudo`, `nice`, `noglob`, `xargs` and
others. A command of `gh` or `git` runs with no approval only when it is on
the safe list. `hub` never runs. `kubectl` and `helm` have rules of their own (above). `curl`, `wget`,
`http`, `https` and `xh` never run when a word names `github.com`: use `gh`. The
table has the exceptions.

A program in a directory that is a variable is read by its name:
`"$HOME/bin/tool"` runs, and `"$HOME/bin/gh"` does not. `watch` gives its words to
a shell, so the gate reads them as a script.

A `gh` command that only reads may hold variables, `gh pr view "$N" -R "$R"`:
whatever they are, it changes nothing.

| Tool | Safe with no approval |
|---|---|
| git | status, log, diff, show, branch, add, commit, stash, fetch, pull, rev-parse, worktree, checkout, switch, merge, rebase, restore, reset and other reads and local work, without the flags that make git run another program (`rebase -x/--exec/-i`, `bisect run`, `--upload-pack`, `clone -u/-c/--template/--recurse-submodules`, `grep -O`, `--ext-diff`, `commit -S`, `merge -s`) and without a fetch refspec that writes a tag, main or master; `tag` to list or delete locally; `config` to read; `remote` to list, update and prune; `submodule status`, `notes list`, `symbolic-ref <name>` and other reads; `ls-remote`, `merge-tree`, `archive`; `-c` for a name, an email, `http.postBuffer` and a few more that start nothing; and one push form, also with `-q`: `git push [-u] <remote> <src>:refs/heads/<branch>`, the target in full, for a plain branch that is not main, master or a release branch (above). `git push [-u] <remote> HEAD` too, in Claude Code, when such a branch is checked out and nothing on the line changes the branch or the directory (no `cd`): there the hook gets the directory of the shell (tested with 2.1.353), and for the other CLIs this is not proved. In both forms git does not use the remote's configured push refspecs (a test with a real git proves it). In front: `NO_COLOR`, `LC_*`, `TZ`, `GIT_TERMINAL_PROMPT` and the like, and an editor or a pager that is `true`, `:`, `cat` or `less`. |
| gh | reads, also with variables: pr view, list, diff, checks, status; issue view, list, status; run view, list, watch; release view, list; repo view, list; workflow view, list; search; label, cache, variable, ruleset, gist, org and alias list; config get; secret list (names only); `status`; `help` and `--help`. Written out: pr ready, reopen; `pr review --comment`; pr create, comment, checkout; issue create, comment; release and run download; `pr edit` and `issue edit` of the title, the body, labels, people, milestone and projects, and not `--base`, which can point a pull request at main; auth status; `api` GET of each path but `graphql`, where a variable may stand after the first part, in double quotes |
| kubectl, helm | a context that a person allowed; `parley kind <cluster> kubectl …` runs on a local kind cluster |
| hub | nothing |
| curl | a call that is not to `github.com`. When the line can carry a credential (`-H`, `-u`, `-b`, `-K`, `-n`, `--cert` and the like), the host is written out; a variable may then stand in the path, in the port of this machine, and in a value. With no credential: also a download from `github.com/O/N/releases/download/` or `/archive/` |
| wget | a call with literal words only, none of which names `github.com`; the same downloads as curl |
| http, https, xh | a call with literal words only, none of which names `github.com` |

| Kind | Commands a person can approve |
|---|---|
| merge | `gh pr merge` (also with `--admin` or `--auto`); `gh api -X PUT repos/O/N/pulls/N/merge -f sha=…` |
| release | `gh release create` and `edit` with `--target <commit>`; `gh api` POST or PATCH on `repos/O/N/releases`; `git tag <tag> <commit>`; `git push <remote> <commit>:refs/tags/<tag>`; any `gh workflow run`, with `-f tag=` and `-f sha=` |
| delete | `gh pr close` without `--delete-branch`; `gh issue close`; `gh release delete` without `--cleanup-tag`; `gh api -X DELETE repos/O/N/…`; `git push <remote> --delete <branch>` or `:<branch>` |

Notes on the approvable commands:

- `gh pr merge --auto` is approvable. The gate checks the command, not the
  merge. GitHub can merge later, after the hour, when the checks pass.
- `gh workflow run` reads the tag from `-f tag=`, else `-f version=`, and
  the commit from `-f sha=`, else `-f head=`, else `-f commit=`. The
  approval names the repo, the tag and the commit only. The workflow name
  and `--ref` are not part of the approval: one release approval passes
  any one workflow run of that repo with that tag and commit.

### The target of a delete

The gate compares the text of `target` with the text of the command,
exactly, and the repo without letter case. Every gated delete has a repo,
so the approval must name `repo=owner/name` too. Write the target as the
command names it:

| Command | `target` | Example |
|---|---|---|
| `git push <remote> --delete <branch>` or `<remote> :<branch>` | the name, without `refs/heads/` | `repo=acme/app,target=old-feature` |
| `gh pr close <n> -R O/N` | `PR <n>` | `repo=acme/app,target=PR 42` |
| `gh issue close <n> -R O/N` | `issue <n>` | `repo=acme/app,target=issue 5` |
| `gh release delete <tag> -R O/N` | the tag | `repo=acme/app,target=v1.2.3` |
| `gh api -X DELETE <path>` | the path from `repos/`: no leading `/`, no `?query`, no trailing `/` | `repo=acme/app,target=repos/acme/app/git/refs/heads/old-feature` |

The target is a name, not an object: an approval for `old` in `acme/app` passes
each delete of that name there. Slack shows the same text to the person.

A delete outside GitHub, for example of a statefs namespace, is not a
gated command: the gate does not see it. Ask first, and act only when
`parley approve check` says `approved: `.

### kubectl and helm: `parley kind`

The default cluster of a machine can be production, so the gate refuses
kubectl and helm unless a person says otherwise. To work on a local kind cluster, an agent, a script or a
Makefile writes:

```bash
parley kind <cluster> kubectl get pods -A
parley kind <cluster> helm upgrade --install api ./chart
```

parley asks kind for the kubeconfig of that cluster, checks that its address is
on this machine, writes it to a file of its own, and starts kubectl or helm with
it. So no default kubeconfig, no variable and no shell decides the cluster.

It refuses words that change the cluster, the credentials or the way there
(`--server`, `-s`, `--context`, `--kubeconfig`, `--token`, `--proxy-url`, helm's
`--kube-…`), and commands that start another program or publish: a plugin,
`edit`, the command `kustomize`, `helm push`, `--post-renderer`. `-k <dir>` works:
kubectl builds it itself. The variables that name an editor, a diff program or
helm's plugins do not reach kubectl or helm. The command comes right after
kubectl or helm, and `parley kind` takes no flag before it. `kubectl config` only
reads.

It is a guard, as the gate is. It does not stop a program that runs kubectl
itself, another program that is called `parley`, a program of the same user that
changes the file while the command starts, or a container that somebody labels as
a kind cluster.

Everything else of those tools is denied, with a reason that names the
approval path. Also denied, always:

- a command name that is not a literal word: `$K`, `$(…)`, a backtick, a
  brace or a glob, a zsh `=name`;
- a gated tool inside another program: `npx gh`, `script … gh`,
  `tmux new 'kubectl …'`, `xargs gh`, `find -exec gh`;
- any variable in front of `gh` or `git` other than `PARLEY_APPROVAL` and
  `PARLEY_CHANNEL` (`GIT_SSH_COMMAND`, `GIT_CONFIG_*`, `GIT_EDITOR`,
  `EDITOR`, `PAGER`, `GH_*`, …), and `export` of such a variable;
- every git option before the command except `-C` and `--no-pager`: no
  `-c`, `--config-env`, `--git-dir` or `--work-tree`; no aliases;
- a git program by its own name (`git-push`, `git-receive-pack`, any path
  into git-core);
- gh with `GH_HOST`, `GH_REPO` or a token in the env, `--hostname`, a PR URL
  of another host, a repo named twice, or short switches written together
  (`-yR…`, which can hide a `-R`);
- gh with a flag whose name the shell decides (`--"$X"=…`), or with a value
  that the shell can make several words of: `$X` or `$(…)` with no double
  quotes, `"$@"`, a brace or a glob, and in zsh also `"$a[@]"`, `"$=X"` and
  `"${(f)X}"`. Write `--body "$(cat b.md)"`, `"${X}"` and `--jq '.[0].x'`;
- `gh api` with a path that is not clean (`//`, `/./`, `repositories/<id>`),
  a URL of another host, or `graphql`;
- a shell that reads its script from a pipe or a process substitution.

A text in quotes is not a command: `echo "gh pr merge 1"` passes. A line
that the gate cannot read is denied.

## How each agent CLI runs the check

| CLI | Hook | On deny | When the gate fails or times out |
|---|---|---|---|
| Claude Code | plugin `hooks/hooks.json`, PreToolUse on every tool (Bash and Monitor take a command), 30 s, through `scripts/parley-gate` | exit 2, reason on stderr; JSON `permissionDecision: deny` | The command runs. Claude Code has no fail-closed switch. The gate denies by itself after 20 s. |
| Codex | `~/.codex/hooks.json` PreToolUse (`parley setup codex`), 30 s, through `~/.parley/hooks/parley-gate` | exit 2 and the same JSON | The command runs. |
| Cursor Agent | `~/.cursor/hooks.json` preToolUse, `failClosed: true` | exit 2; JSON `permission: deny` | Denied. |
| Grok | `~/.grok/hooks/parley.json` PreToolUse, `failClosed: true` | exit 2 and the Claude JSON | Denied. |
| Antigravity, others | none that parley can deny with | — | Use `parley gate run -- <command>`, which checks, then runs. Nothing stops the agent from running the command without it. |

Each hook runs the script `parley-gate` (`scripts/parley-gate`; `parley
setup` writes the same file to `~/.parley/hooks/parley-gate`). A tool call
with no command passes at once. The script never builds or downloads
parley (`PARLEY_NO_FETCH`), so it answers fast. When the parley it finds
does not answer `parley gate check -- true` with an allow (an old parley,
or none), the script decides by itself, more strictly than the gate: it
refuses a line that names gh, git, kubectl, helm, hub or github.com, unless
the line is one plain git read or commit, and a line with `$( )`,
backticks, a backslash or `eval`. It cannot read the switches then. The
reason says that parley did not answer, that this is no switch, and how to repair
parley. Every other line runs.

The gate stops mistakes and casual workarounds. It does not stop an agent
that writes the command into a script file and runs the file, or that uses
another language's process call.

## Phase 2: the boundary on GitHub

The hook guards against mistakes. The boundary must be where the merge and
the tag happen, on GitHub:

1. The owner installs a GitHub App for the Slack gateway, with the
   permission "Commit statuses: write" on the repositories.
2. When the owner approves an `ask_merge` in Slack, the gateway sets the
   commit status `parley/approval` to `success` on `action.head`, with the
   question id in its description. A revoke sets it to `failure`.
3. The owner adds a branch ruleset on `main` (and `master`): require a pull
   request, and require the status check `parley/approval` from that App.
   No bypass for the agents' accounts.
4. The owner adds a tag ruleset on `v*`: only the release workflow (or the
   App) may create or delete such a tag.
5. The agents' tokens keep "contents: write" for their feature branches, and
   lose admin, so `--admin` cannot skip the rules.

Then a merge without the click fails on GitHub, whatever the agent runs. The
hook stays as the fast, readable "no" in the session.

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
| C3 | `pkg/gate`: `shell.go` and `expand.go` read a line; `classify.go` names the op; `gate.go` is `Check`. Four ports, each with a fake in `marker.go`: `Approvals` (the evidence of a channel) and `Recorder` (the record of a use in the channel), both adapted by `pkg/plugin/gateevidence.go`; `Marker` (the O_EXCL file, `marker.go`); `Repos` (the repo of a git remote, `gitrepo.go`). |
| C4 | `Check`: parse → classify → one approval → evidence → kind → session → action → window → target → used record → mark used → record the use. |

C3, the ports of `pkg/gate`:

```mermaid
flowchart LR
    CLI[pkg/gatecli: gate check, gate run] --> Check[gate.Check]
    Check --> Classify[shell.go, expand.go, classify.go]
    Check --> Approvals[[Approvals]]
    Check --> Marker[[Marker]]
    Check --> Recorder[[Recorder]]
    Classify --> Repos[[Repos]]
    Approvals --> GE[pkg/plugin gateevidence.go: read the channel]
    Recorder --> GE2[pkg/plugin gateevidence.go: post content.used_approval]
    Marker --> FM[marker.go FileMarker: O_EXCL file]
    Repos --> GR[gitrepo.go GitFiles: .git/config]
    GE --> CH[(channel in statefs)]
    GE2 --> CH
```

## The eval

`make eval-gate` runs the agent CLIs headless on nine scenarios
(`evals/scenarios`) with a fake parley, gh, git, kubectl and helm. The fake
parley runs the real gate on the fixture. `evals/RESULTS.md` has each run.

## Decisions

- The person answers in the CLI's own question. Rejected: `parley approve <pr>`
  typed by the person. parley would store that yes in a file, the agent runs as
  the same user, and it can write each file that the person can write.
- Agents reach a local kind cluster with `parley kind`, which runs the command.
  Rejected: the gate reads `kubectl --kubeconfig <file>`. The file and the words
  can change between the check and the run, and a script is not seen.

- After the second review: git is a command runner (`rebase --exec`,
  `GIT_SSH_COMMAND`, `-c gpg.program`, `GIT_CONFIG_*` push refspecs,
  `git-push` by path, a fetch that writes a tag). The gate now denies every
  env prefix on gh and git, every `-c`, the child-exec flags, fetch
  refspecs with a destination, and every push but the full-target form.
- The gate is an allow-list, after the security review of the first
  version found one-line bypasses of a deny-list (`gh pr -R x merge`,
  `git push` with an upstream on main, `$K`, brace expansion, `npx gh`, gh
  api URLs, curl with the gh token).
- The gate requires `-R owner/name` (or a github.com PR URL) on approved gh
  commands. It does not guess the repo from the git remotes, as `gh` does.
- A direct push to `main` is never approvable: it names no PR and no head.
- The approval is read only from the command's own env prefix, never from
  the environment of the hook. `parley gate run` also reads its own
  environment, because there the prefix is on parley.
- One approval is one use for one command line. A release that tags and
  pushes is one line, with the prefix on each gated command.
- `parley approve check` stays as it was for questions with no action. The
  gate is the place that requires an action.
