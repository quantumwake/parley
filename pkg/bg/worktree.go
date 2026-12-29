package bg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Branch is the branch of the agent's worktree.
func (a Agent) Branch() string { return "parley-bg/" + a.Name }

// AddWorktree gives the agent a worktree of its own from the commit that repo
// is on. It has only what git has: no change that is not committed, and no
// file that git ignores, such as a .env. One that is there is kept.
func (a Agent) AddWorktree(ctx context.Context, repo string) error {
	if _, err := os.Stat(a.Work()); err == nil {
		return nil
	}

	cmd := exec.CommandContext(ctx, "git", "-C", repo, "worktree", "add", "-b", a.Branch(), a.Work(), "HEAD")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return errors.Join(fmt.Errorf("bg: no worktree of %s: %s", repo, strings.TrimSpace(string(out))), err)
	}

	return nil
}
