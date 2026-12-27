// Package gate is the approval gate: it decides whether an agent may run a
// shell command that merges, releases or deletes.
//
// A command that is not gated passes at once, with no network call. A gated
// command passes only when all of these are true:
//
//  1. It carries PARLEY_APPROVAL=<question id> PARLEY_CHANNEL=<channel> as
//     an env prefix.
//  2. The Slack gateway approved that question (the logic of `parley
//     approve check`, in pkg/plugin), for the permission that the command
//     needs: a merge needs an ask_merge, and so on.
//  3. This session posted the question.
//  4. The question's content.action names what the command does: the repo,
//     the PR and the head commit of a merge; the repo, the tag and the
//     commit of a release; the target of a delete. The decision carries the
//     same action.
//  5. The decision is new: 1 hour for a merge, 15 minutes for a release or
//     a delete, from decided_at. A decision dated up to ClockSkew (5
//     minutes) ahead passes, so the longest window is 65 or 20 minutes.
//  6. Nobody used the approval before. When it allows, the gate claims the
//     approval on this machine (an O_EXCL file) and writes a record of the
//     use to the channel, which the judge reads; an agent can delete the
//     file, not the record. An approval works once.
//
// A refusal, a revoke, a choice or any other answer denies. An instruct post
// never approves: only a decision of the gateway counts. kubectl and helm
// are always denied.
//
// The gate is a guard against mistakes, not a security boundary: a script
// file or another language can still run a merge. The boundary is on
// GitHub (docs/design/12_approval-gate.md, phase 2).
//
// Layers (hexagonal):
//   - shell.go, expand.go, classify.go: pure; a command line to the ops it
//     runs.
//   - gate.go: Check, the use case. It reads approvals through the
//     Approvals port, marks them used on this machine through the Marker
//     port, and records the use in the channel through the Recorder port.
//   - ask.go: the question to the person at the terminal, for an agent CLI
//     that can ask; github.go: the adapter of GitHub, which gives its facts.
//   - marker.go: the file adapter of Marker, and the fakes of Marker,
//     Approvals, Recorder and Repos; gitrepo.go: the file adapter of Repos.
//   - pkg/plugin/gateevidence.go: the adapter of Approvals and Recorder on
//     a channel.
//   - cmd/parley/gate.go: `parley gate check` and `parley gate run`, and the
//     hook replies of each agent CLI.
package gate

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The windows of an approval, from the decision.
const (
	MergeWindow = time.Hour
	OtherWindow = 15 * time.Minute
	// ClockSkew is how far in the future a decision may be dated.
	ClockSkew = 5 * time.Minute
)

// The exits of `parley gate check`.
const (
	ExitAllow = 0
	ExitDeny  = 1
	ExitError = 2
)

// The env prefix that names an approval.
const (
	EnvApproval = "PARLEY_APPROVAL"
	EnvChannel  = "PARLEY_CHANNEL"
)

// Evidence is what the rows of a channel prove about one question.
type Evidence struct {
	Approved        bool   // the gateway approved it (approve check's exit 0)
	Line            string // approve check's line: why, in one line
	QuestionKind    string // the kind of the question row: post.ask_merge, ...
	QuestionSession string // the session that posted the question
	QuestionAction  json.RawMessage
	DecisionAction  json.RawMessage // content.slack.action of the decision
	DecidedAt       string          // content.slack.decided_at of the decision
	DecisionTSMs    int64           // ts_ms of the decision row; the gateway writes decided_at at the same time
	Used            bool            // the channel holds a record that the approval was used
}

// Approvals reads what a channel proves about a question.
type Approvals interface {
	Evidence(ctx context.Context, channel, qid string, needs Kind) (Evidence, error)
}

// Marker records on this machine that an approval was used. It is the fast
// first claim: two checks at once cannot both pass it.
type Marker interface {
	// Use marks qid used, at most once. ok is false when it was used before.
	Use(qid string) (ok bool, err error)
}

// Recorder records the use in the channel, where an agent cannot delete it.
// The judge reads it back as Evidence.Used.
type Recorder interface {
	RecordUse(ctx context.Context, channel, qid string, a Action) error
}

// Deps are the ports of Check.
type Deps struct {
	Approvals Approvals
	Marker    Marker
	Recorder  Recorder
	Repos     Repos
	GitHub    GitHub // the facts of a question to the person at the terminal; nil when nothing asks
}

// Request is one command to check.
type Request struct {
	Line    string    // the shell command line
	Dir     string    // where it runs; "" when not known
	InDir   bool      // the shell is known to be in Dir now, also after a cd in an earlier command
	Session string    // the session that runs it
	Now     time.Time // the time of the check
	// CanAsk says that the agent CLI shows a question to the person at the
	// terminal, and runs nothing when no person answers.
	CanAsk bool
	// Gates are the gates that a person turned off, and the contexts that they
	// allowed. The zero value is each gate on.
	Gates Gates
}

// Result is the gate's answer. It prints as one line of JSON.
type Result struct {
	Allow  bool   `json:"allow"`
	Ask    bool   `json:"ask,omitempty"` // the person at the terminal decides; Reason is the question
	Reason string `json:"reason"`
	Exit   int    `json:"-"`
}

func allow(why string) Result { return Result{Allow: true, Reason: why, Exit: ExitAllow} }
func refuse(why string) Result {
	return Result{Reason: why, Exit: ExitDeny}
}

// gated is one gated command of a line, with its approval prefix.
type gated struct {
	op       Op
	approval Word
	channel  Word
}

// Check decides one command line.
func Check(ctx context.Context, req Request, d Deps) Result {
	if req.Gates.Broken != "" {
		req.Gates = Gates{Broken: req.Gates.Broken}
	}

	if req.Gates.AllOff() {
		return allow("each gate is off")
	}

	if len(req.Line) > maxLine {
		return refuse(fmt.Sprintf("the command is longer than %d KB. Put the text in a file first", maxLine/1024) + "." + req.Gates.wayOut(""))
	}

	found, others, why := gatedIn(ctx, req, d)
	if why != "" {
		return refuse(why)
	}

	if len(found) == 0 {
		return allow("not a gated command")
	}

	if req.CanAsk && !namesApproval(found) {
		return askPerson(ctx, req, d, found, others)
	}

	for _, g := range found {
		if g.op.Kind == Force || g.op.Kind == Rerun {
			return refuse(g.op.What + " needs the yes of your user at the terminal, and this CLI does not ask, or the command names an approval of Slack. Ask your user to run it")
		}

		if why := isTag(ctx, g.op, d.GitHub); why != "" {
			return refuse(g.op.What + ": " + why)
		}
	}

	kind, qid, channel, why := oneApproval(found)
	if why != "" {
		return refuse(why)
	}

	return checkApproval(ctx, req, d, found, kind, qid, channel)
}

// maxLine is the longest command line that the gate reads. The longest of
// 22,000 real ones had 48 KB.
const maxLine = 256 * 1024

// gatedIn finds the gated commands of the line, or why it is refused. It ends
// with ctx: a hook that takes too long lets the command run.
// others are the programs of the line that are not gated. A cd is none of them:
// the reader follows it.
func gatedIn(ctx context.Context, req Request, d Deps) (found []gated, others []string, why string) {
	type answer struct {
		found  []gated
		others []string
		why    string
	}
	done := make(chan answer, 1)
	go func() {
		found, others, why := readGated(req, d)
		done <- answer{found, others, why}
	}()

	select {
	case a := <-done:
		return a.found, a.others, a.why
	case <-ctx.Done():
		return nil, nil, "the gate did not finish in time. Write the command more simply." + req.Gates.wayOut("")
	}
}

func readGated(req Request, d Deps) (found []gated, others []string, why string) {
	cmds, err := Parse(req.Line, req.Dir)
	if err != nil {
		return nil, nil, err.Error() + "; write it plainly." + req.Gates.wayOut("")
	}

	if tool := renamed(req.Line, cmds, req.Gates); tool != "" {
		return nil, nil, "the line can copy or link " + tool + " to another name, and the gate cannot see what runs by it." + req.Gates.wayOut(gateOfTool(tool))
	}

	moved := !req.InDir || changesDir.MatchString(req.Line)
	for _, c := range cmds {
		if c.SetsUp && redefines.MatchString(req.Line) {
			c.Unreadable = "the script of eval is not literal"
		}

		op := classify(c, d.Repos, req.Gates)
		if op.gate == KubernetesGate && op.Deny == "" {
			if moves := movesKube(req.Line, c, cmds); moves != "" {
				op.Deny = "the line has a variable, a file with settings, an alias or another user (" + moves + "), so the context can be another cluster. Run the command on a line of its own"
			}
		}

		if op.pushesHead {
			op.Deny = headWhy(op.dir, moved, d.Repos)
		}

		moved = moved || movesHead(c)
		switch {
		case op.Deny != "":
			return nil, nil, op.What + ": " + strings.TrimSuffix(op.Deny, ".") + "." + req.Gates.wayOut(gateOf(c, op))
		case op.Kind != "" && c.Repeats:
			return nil, nil, op.What + ": watch runs the step again and again; run it alone"
		case op.Kind != "":
			found = append(found, gated{op: op, approval: c.Env[EnvApproval], channel: c.Env[EnvChannel]})
		case len(found) > 0 && onlyShows(c):
		default:
			others = append(others, c.Program())
		}
	}

	return found, others, ""
}

// gateOf is the gate that refuses the command c.
func gateOf(c Simple, op Op) string {
	prog := c.Program()
	if op.gate != "" || c.Unreadable != "" || prog == "" || op.What == "an unreadable command" {
		return op.gate
	}

	return GitHubGate
}

// onlyShows says whether a command behind a step can only show its result:
// | tail -5, && echo done, || true.
func onlyShows(c Simple) bool {
	if c.Writes || c.Args[0].Dynamic || c.Args[0].Text != c.Program() {
		return false
	}

	args := c.Args[1:]
	for _, a := range args {
		if a.Dynamic {
			return false
		}
	}

	switch c.Program() {
	case "true", "cat":
		return len(args) == 0
	case "echo":
		return true
	case "head", "tail":
		for _, a := range args {
			if !showCount.MatchString(a.Text) {
				return false
			}
		}

		return true
	}

	return false
}

// showCount is a word of head or tail that names no file.
var showCount = regexp.MustCompile(`^(-[nc]?[+-]?[0-9]*|[+-]?[0-9]+)$`)

// staysOnBranch are the git commands that never change the branch that is
// checked out.
var staysOnBranch = words("add commit status diff log show fetch pull merge reset restore rev-parse push remote ls-files config")

// changesDir finds a change of the directory anywhere in a line. The gate follows
// a cd, but it does not know if the cd worked, or if it ran in a subshell. That is
// good enough to name a repo, and not to say which branch HEAD is.
var changesDir = regexp.MustCompile(`\b(cd|chdir|pushd|popd)\b`)

// movesHead says whether a command can change the branch that is checked out.
func movesHead(c Simple) bool {
	prog, args := c.Program(), c.Args[1:]
	if prog == "gh" {
		return len(args) > 1 && args[0].Text == "pr" && args[1].Text == "checkout"
	}

	for prog == "git" && len(args) > 0 && strings.HasPrefix(args[0].Text, "-") {
		if (args[0].Text == "-C" || args[0].Text == "-c") && len(args) > 1 {
			args = args[1:]
		}

		args = args[1:]
	}

	return prog == "git" && len(args) > 0 && !staysOnBranch[args[0].Text]
}

// headWhy says why HEAD may not be pushed from dir; "" when it may. moved says
// that the line can change the branch or the directory before the push.
func headWhy(dir string, moved bool, repos Repos) string {
	branch := repos.Branch(dir)
	if moved || branch == "" {
		return "the gate cannot tell which branch HEAD is at that time. Write it out: git push -u <remote> HEAD:refs/heads/<branch>"
	}

	return plainBranch(branch)
}

// namesApproval says whether a command of the line names an approval of Slack.
func namesApproval(found []gated) bool {
	for _, g := range found {
		if g.approval != (Word{}) || g.channel != (Word{}) {
			return true
		}
	}

	return false
}

// oneApproval is the one approval that every gated command of a line names.
func oneApproval(found []gated) (Kind, string, string, string) {
	first := found[0]
	for _, g := range found {
		switch {
		case g.op.Kind != first.op.Kind:
			return "", "", "", "one command line may do one kind of gated step; run the " + string(g.op.Kind) + " apart"
		case g.approval.Dynamic || g.channel.Dynamic:
			return "", "", "", "write " + EnvApproval + " and " + EnvChannel + " as plain text"
		case g.approval.Text == "" || g.channel.Text == "":
			return "", "", "", needsApproval(g.op)
		case g.approval != first.approval || g.channel != first.channel:
			return "", "", "", "every gated command of the line must name the same approval"
		}
	}

	return first.op.Kind, first.approval.Text, first.channel.Text, ""
}

func needsApproval(op Op) string {
	return fmt.Sprintf("%s needs an approval: post --kind ask_%s with --action, wait for the person's decision in Slack, then run it with %s=<question id> %s=<channel> in front", op.What, op.Kind, EnvApproval, EnvChannel)
}

func checkApproval(ctx context.Context, req Request, d Deps, found []gated, kind Kind, qid, channel string) Result {
	ev, err := d.Approvals.Evidence(ctx, channel, qid, kind)
	if err != nil {
		return Result{Reason: "the gate cannot read the approval: " + oneLine(err.Error()), Exit: ExitError}
	}

	if !ev.Approved {
		return refuse("not approved: " + oneLine(ev.Line))
	}

	// Only the ask of the kind approves it: an ask_approval, or an older
	// post.question with needs, never passes a gated command.
	if ev.QuestionKind != "post.ask_"+string(kind) {
		return refuse(fmt.Sprintf("only a post.ask_%s approves a %s; ask again with --kind ask_%s", kind, kind, kind))
	}

	if req.Session == "" || ev.QuestionSession != req.Session {
		return refuse("the question was posted by another session; ask again from this session")
	}

	asked, err := ParseAction(ev.QuestionAction)
	if err == nil {
		err = asked.Validate()
	}

	if err != nil {
		return refuse("the question has no usable action (" + err.Error() + "); ask again with --action")
	}

	if asked.Kind != kind {
		return refuse(fmt.Sprintf("the question asks for a %s, and the command is a %s", asked.Kind, kind))
	}

	decided, err := ParseAction(ev.DecisionAction)
	if err != nil || !decided.Equal(asked) {
		return refuse("the decision does not carry the action of the question")
	}

	if why := outsideWindow(kind, ev.DecidedAt, ev.DecisionTSMs, req.Now); why != "" {
		return refuse(why)
	}

	for _, g := range found {
		if why := mismatch(g.op, asked); why != "" {
			return refuse(g.op.What + ": " + why)
		}
	}

	if ev.Used {
		return refuse("this approval was used before (the channel holds the record); ask again")
	}

	ok, err := d.Marker.Use(qid)
	if err != nil {
		return Result{Reason: "the gate cannot mark the approval used: " + oneLine(err.Error()), Exit: ExitError}
	}

	if !ok {
		return refuse("this approval was used before; ask again")
	}

	if err := d.Recorder.RecordUse(ctx, channel, qid, asked); err != nil {
		return Result{Reason: "the gate cannot record the use in the channel: " + oneLine(err.Error()), Exit: ExitError}
	}

	return allow(fmt.Sprintf("approved %s: %s", kind, asked))
}

// DecidedAtLayout is the form of decided_at: UTC with three digits of
// milliseconds, as the gateway writes it.
const DecidedAtLayout = "2006-01-02T15:04:05.000Z"

// outsideWindow says why a decision is too old or from the future, or "".
// decided_at must be in the gateway's form and be the time of the row.
func outsideWindow(kind Kind, decidedAt string, tsMs int64, now time.Time) string {
	at, err := time.Parse(DecidedAtLayout, decidedAt)
	if err != nil || at.Format(DecidedAtLayout) != decidedAt {
		return "the decision has no decided_at in the gateway's form"
	}

	if at.UnixMilli() != tsMs {
		return "the decision's decided_at is not the time of its row"
	}

	window := OtherWindow
	if kind == Merge {
		window = MergeWindow
	}

	age := now.Sub(at)
	switch {
	case age < -ClockSkew:
		return "the decision is dated in the future"
	case age > window:
		return fmt.Sprintf("the approval expired: a %s approval lasts %s from the decision; ask again", kind, window)
	}

	return ""
}

// mismatch says how a command differs from the action, or "".
func mismatch(op Op, a Action) string {
	switch op.Kind {
	case Merge:
		return firstReason(
			sameRepo(op.Repo, a.Repo),
			cond(op.PR != a.PR, fmt.Sprintf("the approval is for PR %d, not PR %d", a.PR, op.PR)),
			cond(op.Head != a.Head, "the head commit is not the approved head"),
		)
	case Release:
		return firstReason(
			sameRepo(op.Repo, a.Repo),
			cond(op.Tag != a.Tag, "the approval is for tag "+a.Tag+", not "+op.Tag),
			cond(op.Head != a.Head, "the commit is not the approved head"),
		)
	}

	return deleteMismatch(op, a)
}

func deleteMismatch(op Op, a Action) string {
	return firstReason(
		cond(op.Target != a.Target, "the approval is for "+a.Target+", not "+op.Target),
		cond(a.Repo == "" && op.Repo != "", "the approval does not name the repo "+op.Repo),
		cond(a.Repo != "" && !strings.EqualFold(op.Repo, a.Repo), "the approval is for repo "+a.Repo+", not "+orUnknown(op.Repo)),
	)
}

func sameRepo(cmd, approved string) string {
	return cond(!strings.EqualFold(cmd, approved), "the approval is for repo "+approved+", not "+orUnknown(cmd))
}

func orUnknown(s string) string {
	if s == "" {
		return "a repo the gate cannot tell"
	}

	return s
}

func cond(bad bool, why string) string {
	if bad {
		return why
	}

	return ""
}

func firstReason(reasons ...string) string {
	for _, r := range reasons {
		if r != "" {
			return r
		}
	}

	return ""
}

// oneLine keeps a reason on one line.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
