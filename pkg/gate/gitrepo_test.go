package gate

import (
	"os"
	"path/filepath"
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

	write(t, filepath.Join(root, ".git", "refs", "tags", "v1"), "abc\n")
	write(t, filepath.Join(root, ".git", "packed-refs"), "# pack-refs with: peeled\nabc refs/tags/rel-9\nabd refs/heads/x\n")
	g := GitFiles{}
	for name, want := range map[string]bool{"v1": true, "rel-9": true, "x": false, "v2": false} {
		if got := g.TagExists(sub, name); got != want {
			t.Errorf("tag %s: %v", name, got)
		}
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

	write(t, filepath.Join(main, ".git", "refs", "tags", "t1"), "abc\n")
	g := GitFiles{}
	if !g.TagExists(wt, "t1") {
		t.Error("a tag of the main checkout is not seen from the worktree")
	}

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
	if g.TagExists("", "v1") {
		t.Error("an unknown directory has a tag")
	}

	bad := t.TempDir()
	write(t, filepath.Join(bad, ".git"), "not a gitdir line")
	if g.TagExists(bad, "v1") {
		t.Error("a bad .git file has a tag")
	}

	if _, ok := g.RemoteRepo(bad, "origin"); ok {
		t.Error("a bad .git file has a remote")
	}

	noConfig := t.TempDir()
	write(t, filepath.Join(noConfig, ".git", "HEAD"), "ref: refs/heads/x\n")
	if _, ok := g.RemoteRepo(noConfig, "origin"); ok {
		t.Error("no config has a remote")
	}

	if g.TagExists("/", "v1") && !exists("/.git") {
		t.Error("the root has a tag")
	}
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
