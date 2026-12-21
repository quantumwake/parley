package gate

// ask.go is the second way to a yes: the agent CLI asks the person at the
// terminal. The gate answers Ask with a question, the CLI shows its own
// prompt, and a yes there runs this one command. parley stores nothing, so
// there is no approval that an agent can write or use again.
//
// The question holds only what the gate read in the command and on GitHub:
// no text of the agent goes into it.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// GitHub reads the facts that the question states.
type GitHub interface {
	// Pull is the state of a pull request now.
	Pull(ctx context.Context, repo string, n int) (Pull, error)
	// HasCommit says whether the repository has this commit.
	HasCommit(ctx context.Context, repo, sha string) (bool, error)
	// BranchHead is the newest commit of a branch.
	BranchHead(ctx context.Context, repo, branch string) (string, error)
	// DefaultBranch is the name of the main branch of the repository.
	DefaultBranch(ctx context.Context, repo string) (string, error)
}

// Pull is a pull request on GitHub.
type Pull struct {
	State string // open or closed
	Head  string // its newest commit
	Base  string // the branch it goes into
}

var (
	// plainName is a tag, a branch, a path or a workflow that a question may
	// show: a name with a space can be a sentence of the agent.
	plainName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./+@-]{0,199}$`)
	// loops makes a line run its step more than once.
	loops = regexp.MustCompile(`(^|[;&|({\n])\s*(while|until)\s`)
)

// askPerson makes the question for the one gated command of a line, or says why
// the CLI does not ask.
func askPerson(ctx context.Context, req Request, d Deps, found []gated, others []string) Result {
	switch {
	case len(found) > 1:
		return refuse("your user can approve one step at a time: run each merge, release or delete as a command of its own")
	case len(others) > 0:
		return refuse("your user approves the step and nothing else: run it alone, without " + others[0])
	case loops.MatchString(req.Line):
		return refuse("your user approves the step one time: run it without a loop")
	case d.GitHub == nil:
		return refuse(needsApproval(found[0].op))
	}

	op := found[0].op
	text, err := question(ctx, op, d.GitHub)
	if err != nil {
		return refuse(op.What + ": " + oneLine(err.Error()))
	}

	return Result{Ask: true, Reason: text, Exit: ExitDeny}
}

func question(ctx context.Context, op Op, gh GitHub) (string, error) {
	if op.What == "gh pr close" {
		return closeQuestion(ctx, op, gh)
	}

	for _, name := range []string{op.Tag, op.Target, op.Repo, op.Run} {
		if name != "" && !plainName.MatchString(name) {
			return "", fmt.Errorf("the name %q is not a plain name, so your user is not asked", name)
		}
	}

	if op.Repo == "" {
		return "", fmt.Errorf("the gate cannot tell which repo this is for")
	}

	switch op.Kind {
	case Merge:
		return mergeQuestion(ctx, op, gh)
	case Release:
		return releaseQuestion(ctx, op, gh)
	case Force:
		return forceQuestion(ctx, op, gh)
	}

	return deleteQuestion(ctx, op, gh)
}

func mergeQuestion(ctx context.Context, op Op, gh GitHub) (string, error) {
	pull, err := gh.Pull(ctx, op.Repo, op.PR)
	switch {
	case err != nil:
		return "", err
	case pull.State != "open":
		return "", fmt.Errorf("PR %d of %s is not open", op.PR, op.Repo)
	case !strings.EqualFold(pull.Head, op.Head):
		return "", fmt.Errorf("PR %d is at %s on GitHub, and the command names %s. Look at the new commits, then name the new head", op.PR, pull.Head, op.Head)
	case !plainName.MatchString(pull.Base):
		return "", fmt.Errorf("the base branch has no plain name")
	}

	return fmt.Sprintf("Merge PR %d of %s into %s, at commit %s%s?", op.PR, op.Repo, pull.Base, op.Head, op.Notes), nil
}

func closeQuestion(ctx context.Context, op Op, gh GitHub) (string, error) {
	pull, err := gh.Pull(ctx, op.Repo, op.PR)
	if err != nil {
		return "", err
	}

	if pull.State != "open" {
		return "", fmt.Errorf("PR %d of %s is not open", op.PR, op.Repo)
	}

	return fmt.Sprintf("Close PR %d of %s, with no merge?", op.PR, op.Repo), nil
}

func releaseQuestion(ctx context.Context, op Op, gh GitHub) (string, error) {
	ok, err := gh.HasCommit(ctx, op.Repo, op.Head)
	if err != nil {
		return "", err
	}

	if !ok {
		return "", fmt.Errorf("%s has no commit %s on GitHub", op.Repo, op.Head)
	}

	step := "Release"
	switch {
	case op.Run != "":
		step = "Start the workflow " + op.Run + " for"
	case op.What == "git tag":
		step = "Make the local tag"
	}

	return fmt.Sprintf("%s %s of %s, at commit %s%s?", step, op.Tag, op.Repo, op.Head, op.Notes), nil
}

func forceQuestion(ctx context.Context, op Op, gh GitHub) (string, error) {
	main, err := gh.DefaultBranch(ctx, op.Repo)
	if err != nil {
		return "", err
	}

	if strings.EqualFold(op.Target, main) {
		return "", fmt.Errorf("%s is the main branch of %s: it is never forced", main, op.Repo)
	}

	now, err := gh.BranchHead(ctx, op.Repo, op.Target)
	if err != nil {
		return "", err
	}

	if !strings.EqualFold(now, op.Old) {
		return "", fmt.Errorf("%s is at %s on GitHub, and the command names %s. Look at the new commits first", op.Target, now, op.Old)
	}

	return fmt.Sprintf("Force push: replace commit %s of the branch %s in %s with %s? Commits that are only on the old one are lost.", op.Old, op.Target, op.Repo, op.Head), nil
}

func deleteQuestion(ctx context.Context, op Op, gh GitHub) (string, error) {
	main, err := gh.DefaultBranch(ctx, op.Repo)
	if err != nil {
		return "", err
	}

	branch := op.Target
	if _, ref, ok := strings.Cut(op.Target, "/git/refs/heads/"); ok {
		branch = ref
	}

	if strings.EqualFold(branch, main) {
		return "", fmt.Errorf("%s is the main branch of %s: it is never deleted here", main, op.Repo)
	}

	return fmt.Sprintf("Delete %s in %s (%s)%s?", op.Target, op.Repo, op.What, op.Notes), nil
}
