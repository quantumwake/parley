package gate

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

const gitConfig = `[core]
	bare = false
[remote "origin"]
	fetch = +refs/heads/*:refs/remotes/origin/*
	url = git@github.com:acme/app.git
[remote "up"]
	url = https://github.com/acme/up
[remote "broken"]
	url = not a url
[remote "nourl"]
	fetch = x
`

func TestGitFilesReadsACheckout(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/feature/x\n")
	write(t, filepath.Join(root, ".git", "config"), gitConfig)
	sub := filepath.Join(root, "a", "b")
	_ = os.MkdirAll(sub, 0o700)

	g := GitFiles{}
	if b := g.Branch(sub); b != "feature/x" {
		t.Errorf("branch %q", b)
	}

	write(t, filepath.Join(root, ".git", "HEAD"), "154bec2a9f0e1d2c3b4a5968778695a4b3c2d1e0\n")
	if a, b := g.Branch(sub), g.Branch("/"); a != "" || b != "" {
		t.Errorf("no branch is checked out: %q %q", a, b)
	}

	for _, c := range []struct{ remote, want string }{
		{"", "acme/app"}, {"origin", "acme/app"}, {"up", "acme/up"},
		{"https://github.com/o/n.git", "o/n"}, {"ssh://git@github.com:22/o/n.git", "o/n"}, {"git@example.test:o/n", "o/n"},
		{"broken", ""}, {"nourl", ""}, {"missing", ""}, {"http://x/", ""},
	} {
		got, ok := g.RemoteRepo(sub, c.remote)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("%q: %q %v, want %q", c.remote, got, ok, c.want)
		}
	}

}

func TestGitFilesReadsALinkedWorktree(t *testing.T) {
	main := t.TempDir()
	write(t, filepath.Join(main, ".git", "config"), gitConfig)
	wtGit := filepath.Join(main, ".git", "worktrees", "wt")
	write(t, filepath.Join(wtGit, "HEAD"), "ref: refs/heads/wt-branch\n")
	write(t, filepath.Join(wtGit, "commondir"), "../..\n")

	wt := t.TempDir()
	write(t, filepath.Join(wt, ".git"), "gitdir: "+wtGit+"\n")

	g := GitFiles{}
	if r, ok := g.RemoteRepo(wt, "up"); !ok || r != "acme/up" {
		t.Errorf("remote %q %v", r, ok)
	}

	// A relative gitdir is read from the worktree.
	rel, _ := filepath.Rel(wt, wtGit)
	write(t, filepath.Join(wt, ".git"), "gitdir: "+rel+"\n")
	if r, ok := g.RemoteRepo(wt, "origin"); !ok || r != "acme/app" {
		t.Errorf("relative gitdir: %q %v", r, ok)
	}
}

func TestGitFilesWithNoCheckout(t *testing.T) {
	g := GitFiles{}
	if _, ok := g.RemoteRepo("", "origin"); ok {
		t.Error("an unknown directory has a remote")
	}

	bad := t.TempDir()
	write(t, filepath.Join(bad, ".git"), "not a gitdir line")

	if _, ok := g.RemoteRepo(bad, "origin"); ok {
		t.Error("a bad .git file has a remote")
	}

	noConfig := t.TempDir()
	write(t, filepath.Join(noConfig, ".git", "HEAD"), "ref: refs/heads/x\n")
	if _, ok := g.RemoteRepo(noConfig, "origin"); ok {
		t.Error("no config has a remote")
	}

	if _, ok := g.RemoteRepo("/", "origin"); ok && !exists("/.git") {
		t.Error("the root has a remote")
	}
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// With the target written in full, git does not use the remote's push
// refspecs from the config. A real git and a local bare remote: the safe
// push form lands on the feature branch, while the short form, which the
// gate denies, follows the config to main (review round 2).
func TestExplicitPushIgnoresConfiguredPushRefspecs(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on PATH")
	}

	root := t.TempDir()
	remote, work := filepath.Join(root, "remote.git"), filepath.Join(root, "work")
	env := append(os.Environ(), "HOME="+root, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.test", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.test")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}

		return strings.TrimSpace(string(out))
	}

	run(root, "init", "-q", "--bare", "-b", "main", remote)
	run(root, "init", "-q", "-b", "main", work)
	run(work, "commit", "-q", "--allow-empty", "-m", "base")
	run(work, "remote", "add", "origin", remote)
	run(work, "push", "-q", "origin", "HEAD:refs/heads/main")
	base := run(remote, "rev-parse", "refs/heads/main")
	run(work, "checkout", "-q", "-b", "feature")
	run(work, "commit", "-q", "--allow-empty", "-m", "feature")
	run(work, "config", "--add", "remote.origin.push", "refs/heads/feature:refs/heads/main")

	if op := opOf(t, "git push -u origin HEAD:refs/heads/feature", testRepos); op != (Op{}) {
		t.Fatalf("the safe form is denied: %+v", op)
	}

	run(work, "push", "-q", "-u", "origin", "HEAD:refs/heads/feature")
	if got := run(remote, "rev-parse", "refs/heads/main"); got != base {
		t.Fatalf("the explicit push moved main: %s, want %s", got, base)
	}

	if run(remote, "rev-parse", "refs/heads/feature") != run(work, "rev-parse", "HEAD") {
		t.Fatal("the explicit push did not land on feature")
	}

	// HEAD alone goes to the branch of the same name, whatever the settings say.
	run(work, "config", "push.default", "upstream")
	run(work, "config", "branch.feature.merge", "refs/heads/main")
	run(work, "commit", "-q", "--allow-empty", "-m", "second")
	run(work, "push", "-q", "-u", "origin", "HEAD")
	if main, feature := run(remote, "rev-parse", "refs/heads/main"), run(remote, "rev-parse", "refs/heads/feature"); main != base || feature != run(work, "rev-parse", "HEAD") {
		t.Fatalf("the push of HEAD: main %s, want %s; feature %s", main, base, feature)
	}

	run(work, "commit", "-q", "--allow-empty", "-m", "third")
	// The control: the short form follows the config, and the gate denies it.
	if op := opOf(t, "git push origin feature", testRepos); op.Deny == "" {
		t.Fatal("the short form is allowed")
	}

	run(work, "push", "-q", "origin", "feature")
	if run(remote, "rev-parse", "refs/heads/main") == base {
		t.Fatal("the control did not move main: the config refspec was not used")
	}
}
