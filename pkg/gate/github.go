package gate

// github.go is the adapter of GitHub on the gh program: it only reads, with
// gh's own sign-in.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// GHProgram is GitHub through `gh api`.
type GHProgram struct {
	// Read answers the JSON of a path of api.github.com. Nil runs gh.
	Read func(ctx context.Context, path string) ([]byte, error)
}

func (g GHProgram) read(ctx context.Context, path string, into any) error {
	read := g.Read
	if read == nil {
		read = runGH
	}

	b, err := read(ctx, path)
	if err != nil {
		return fmt.Errorf("the gate cannot read %s on GitHub, so your user is not asked: %w", path, err)
	}

	if err := json.Unmarshal(b, into); err != nil {
		return fmt.Errorf("the gate cannot read the answer of GitHub for %s", path)
	}

	return nil
}

// Pull reads a pull request.
func (g GHProgram) Pull(ctx context.Context, repo string, n int) (Pull, error) {
	var doc struct {
		State string `json:"state"`
		Head  struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	err := g.read(ctx, fmt.Sprintf("repos/%s/pulls/%d", repo, n), &doc)
	return Pull{State: doc.State, Head: doc.Head.SHA, Base: doc.Base.Ref}, err
}

// HasCommit reads a commit by its full id.
func (g GHProgram) HasCommit(ctx context.Context, repo, sha string) (bool, error) {
	var doc struct {
		SHA string `json:"sha"`
	}
	err := g.read(ctx, "repos/"+repo+"/commits/"+sha, &doc)
	return strings.EqualFold(doc.SHA, sha), err
}

// BranchHead reads the newest commit of a branch.
func (g GHProgram) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	var doc struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err := g.read(ctx, "repos/"+repo+"/git/ref/heads/"+branch, &doc)
	return doc.Object.SHA, err
}

// DefaultBranch reads the main branch of a repository.
func (g GHProgram) DefaultBranch(ctx context.Context, repo string) (string, error) {
	var doc struct {
		DefaultBranch string `json:"default_branch"`
	}
	err := g.read(ctx, "repos/"+repo, &doc)
	if err == nil && doc.DefaultBranch == "" {
		err = fmt.Errorf("GitHub does not say which branch of %s is the main one", repo)
	}

	return doc.DefaultBranch, err
}

// runGH runs gh on github.com, whatever the variables of the session say.
func runGH(ctx context.Context, path string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", "api", "--hostname", "github.com", "-X", "GET", path)
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); name != "GH_HOST" && name != "GH_REPO" && name != "GH_DEBUG" {
			cmd.Env = append(cmd.Env, kv)
		}
	}

	out, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); ok {
		return nil, errors.New(oneLine(string(exit.Stderr)))
	}

	return out, err
}
