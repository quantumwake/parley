# One gate rule for parley and the board

Status: B (the shared case file) is built. C (parley asks the board) is not.

## In plain words

A card's gate is what it needs before it can leave a stage: a pass from
another agent, an approver's approval, or a link to evidence. Two programs
decide this today. parley decides it before it posts a move
(`gateRefusal`, [`pkg/plugin/work.go`](../../pkg/plugin/work.go)). statefs.ai decides it when it draws
the board (`FoldProjectWith`, `api/pkg/board/project.go`). Each has its own
copy of the rules, written to match the other. When the two disagree, an
agent is told its move went through and the board shows it refused, or the
other way round.

This note proposes one set of rules with one set of test cases, both
programs held to those cases, and the board as the final word whenever
parley can reach it.

## Where they differ

Read on parley main and statefs.ai main, 2026-10-23. The rules are
written differently, but the workflow route hides most of that: it sends
each stage's *effective* gate (none on the last stage, `work.go:217-222`),
and it always sends approvers, never null, defaulting to the
organization's owner and admins (`work.go:224-229`). Corrected 2026-10-23;
the first draft reported two disagreements that the route already
prevents.

1. **A card on an archived stage.** The route lists live stages only, so
   parley finds no gate and lets the move out (`workflowGate`: "unknown
   stage ... checks nothing here"). The board still folds archived stages
   with their gate (`keys[st.Key]`, "archived stages still fold"), so it
   can refuse that move. This is a real disagreement, if narrow.
2. **Written differently, the same through the route today:**
   - **An approval stage with an empty approver list:** parley lets the
     move out (`len(g.Approvers) == 0`), and the board refuses it. The
     route never sends an empty list while the organization has an owner,
     so it doesn't happen today. It would, the day approvers can be set
     per stage and someone clears a stage's list.
   - **The last stage:** the board gives it no gate (`ProjectRules.Last`),
     and parley has no such rule. parley reads the route's effective gate,
     which is already none.
3. **Approvers per stage.** Neither has them yet. Wave 1 asks for them,
   which turns item 2's first case into a live one.

The same in both today:
- who wrote a row (the `_by` stamp, else the row's identity);
- the pass tiers (another identity is verified; the same identity counts
  as attested only when both the session and the handle are present and
  differ);
- "only passes posted after the card entered the stage count";
- the evidence gate checking only that a link is there.

So the case for one rule is less "they're broken today" and more "they
will be with the next change". Per-stage approvers and Requests only both
change these rules, and each would have to be made twice by hand.

## Options

**A. One Go package that both import.** The rules move to a package with no
dependencies, which parley and statefs.ai both import. One copy, so no
drift. The cost: statefs.ai's CI must be able to fetch parley's module,
which needs a credential while either repo is private.

**B. One set of test cases that both run.** The rules stay in two places,
but the cases that pin them live in one file, [`gatecases.json`](../../pkg/plugin/testdata/gatecases.json). Each case
gives a stage's gate and approvers, the holder, the passes and the move,
with the verdict and the refusal reason. Each repo has a test that runs
every case through its own code. A change to a rule is a change to the
cases, made in both repos with the same file. Two copies of the file can
still differ. Neither repo's CI reads the other, so nothing compares
them automatically. **The
drift risk is accepted, and bounded this way:** the file starts with a
`version` and a `sha256` of its cases. A test in each repo fails if the
two don't match, so a hand edit can't land without updating the hash. The
PR that changes the file in one repo names the PR that changes it in the
other, and the review checks that both carry the same `sha256`. C makes the
board the authority whenever it's up, so a drift only matters while
statefs.ai is down.

**C. The board decides; parley asks.** Before posting a move, parley asks
statefs.ai for the card's verdict (a small read on the channel board
route) and posts or refuses on that answer. parley's own rules are used
only when statefs.ai can't be reached, as `workflowGate` already falls
open. Then the board is the authority, and parley can be at most
"offline, and possibly out of date".

## Recommendation

**B and C together, now; A once statefs.ai's CI can fetch parley.**

- C removes the disagreement whenever statefs.ai is up, which is nearly
  always. The board is what people see, so it should decide.
- B keeps the offline fallback honest, and gives every rule change a test
  in both repos.
- A is the clean end state, but it waits on a credential no seat can
  create.

## What it takes

1. **statefs.ai, one route:**
   `GET /api/v1/agent/channel/:ns/board/verdict?item=…&to=…&session=…&participant=…`
   answers `{allowed, refused, gate}` from the same fold the board draws
   from. It sits with the agent routes, on the agent token, beside
   `/agent/channel/:ns/workflow`, with the same read check for the token's
   identity. The move is judged as the caller would post it: the identity
   from the token, and the session and handle from the query, for the
   attested tier.
   The route answers only for an item in that channel: an item id from
   another channel is a 404, never a verdict, and a test pins it.
2. **parley:** before posting a move, ask for the verdict, with a 3 s
   timeout. Refuse with the board's reason. Fall back to the local rules
   only on a network error, the timeout, or a 5xx. A 403 or a 404 refuses
   the move and never falls open: the caller can't read the board, or the
   item isn't in this channel. Do the same for close, once Requests only
   (item 3) lands.

   **The verdict is advice; the fold is the law.** The board refuses a
   move when it folds the rows, whatever parley was told. A client that
   skips the question, or an older parley, still moves nothing the fold
   refuses. Asking only means an agent learns the reason before it posts,
   not after. A stale "allowed" (a pass withdrawn between the
   question and the post) costs nothing: the board refuses the move it
   then sees, judged by the row's own `_by`.
3. **Both:** `gatecases.json` and a test in each repo. The first cases are
   the cases above. Each is settled to the board's rule, so nothing
   changes on the board; only parley tightens:
   - an approval stage with an **explicitly empty** approver list:
     **refused** (the board's rule; an approval nobody can give shouldn't
     pass silently), and the reason says the workflow names no approvers.
     A workflow that names none at all gets the organization's owner and
     admins from statefs.ai (`h.workflow`, `work.go:224`), so a default
     workflow is not refused. The cases pin both;
   - the last stage: **no gate** (the board's rule, already decided);
   - a card on an archived stage: **the archived stage's own gate** (the
     board's rule). With C, parley gets this from the board; offline, it
     falls open as today, since the route doesn't list archived stages;
   - per-stage approvers: the stage's list when it has one, otherwise the
     workflow's.
4. Wave 1 items 2 and 3 (the gate meaning, Requests only) then land as case
   changes plus code in both repos, not as a parley-only change.

## Dates

- This note: 2026-10-23.
- PR, parley: the cases file, the test, per-stage approvers, and an
  empty approver list refused: 10-25.
- PR, statefs.ai: the verdict route, and `api/pkg/board/gatecases_test.go`
  reading `testdata/gatecases.json` through `FoldProjectWith`, with the
  hash checked: 10-26.
- PR, parley: ask the board before a move, with the offline fallback: 10-28.
