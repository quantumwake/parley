package scope

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "protocol.file.allow=always"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// places is a real layout: a repository with a submodule, a linked worktree of
// each, a bare repository with two worktrees, and a plain folder.
func places(t *testing.T) map[string]string {
	t.Helper()
	root := realPath(t.TempDir())
	t.Setenv("PARLEY_HOME", filepath.Join(root, "home"))
	at := func(p ...string) string { return filepath.Join(append([]string{root}, p...)...) }
	for _, d := range []string{at("lib"), at("repo", "web"), at("plain", "sub"), at("other")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	git(t, at("lib"), "init", "-q")
	git(t, at("lib"), "commit", "-q", "--allow-empty", "-m", "x")
	git(t, at("repo"), "init", "-q")
	git(t, at("repo"), "submodule", "--quiet", "add", at("lib"), "mod")
	git(t, at("repo"), "commit", "-q", "-m", "x")
	git(t, at("repo"), "worktree", "add", "-q", at("tree-a"))
	git(t, at("repo"), "worktree", "add", "-q", at("tree-b"))
	git(t, at("repo", "mod"), "worktree", "add", "-q", at("mod-tree"))
	git(t, root, "clone", "-q", "--bare", at("lib"), "bare.git")
	git(t, at("bare.git"), "worktree", "add", "-q", at("bare-a"))
	git(t, at("bare.git"), "worktree", "add", "-q", at("bare-b"))
	return map[string]string{
		"repo": at("repo"), "web": at("repo", "web"), "mod": at("repo", "mod"), "tree-a": at("tree-a"), "tree-b": at("tree-b"),
		"mod-tree": at("mod-tree"), "bare-a": at("bare-a"), "bare-b": at("bare-b"), "plain": at("plain"), "sub": at("plain", "sub"), "other": at("other"),
	}
}

// Wherever the user says it, the whole project is off, and nothing else.
func TestWhatOneProjectCovers(t *testing.T) {
	repo := []string{"mod", "mod-tree", "repo", "tree-a", "tree-b", "web"}
	for said, want := range map[string][]string{
		"repo": repo, "web": repo, "tree-a": repo,
		"mod": {"mod", "mod-tree"}, "mod-tree": {"mod", "mod-tree"},
		"bare-a": {"bare-a", "bare-b"},
		"plain":  {"plain", "sub"}, "sub": {"sub"},
	} {
		t.Run(said, func(t *testing.T) {
			at := places(t)
			if _, changed, err := SetProjectRecord(at[said], false, time.Now()); err != nil || !changed {
				t.Fatal(changed, err)
			}

			var got []string
			for name, dir := range at {
				if RecordRule(dir).Project != "" {
					got = append(got, name)
				}
			}

			if slices.Sort(got); !slices.Equal(got, want) {
				t.Errorf("off in %s covers %v, want %v", said, got, want)
			}

			if !For("", at[said]).On {
				t.Error("parley itself is off there")
			}
		})
	}
}

// The rule does not live in the project: nothing that happens to its files
// turns recording on.
func TestTheProjectsFilesDoNotTurnRecordingOn(t *testing.T) {
	at := places(t)
	if _, _, err := SetProjectRecord(at["tree-a"], false, time.Now()); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(at["web"], ".parley-record"), []byte("on\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	git(t, at["repo"], "worktree", "remove", "--force", at["tree-a"])
	git(t, at["repo"], "clean", "-ffdxq")
	for _, name := range []string{"repo", "mod", "tree-b"} {
		if RecordRule(at[name]).Project == "" {
			t.Errorf("%s may be recorded", name)
		}
	}

	// The entry stays when the whole folder is gone.
	project := RecordRule(at["repo"]).Project
	if err := os.RemoveAll(at["repo"]); err != nil {
		t.Fatal(err)
	}

	if !StillNotRecorded(project) || RecordRule(at["web"]).Project != project {
		t.Error("the project's folder is gone, and so is the rule")
	}
}

func TestTheListOfProjects(t *testing.T) {
	at := places(t)
	now := time.UnixMilli(1_700_000_000_000)
	for _, dir := range []string{at["plain"], at["sub"]} {
		if _, _, err := SetProjectRecord(dir, false, now); err != nil {
			t.Fatal(err)
		}
	}

	if got, changed, err := SetProjectRecord(at["plain"], false, now.Add(time.Hour)); err != nil || changed || !slices.Equal(got, []string{at["plain"]}) {
		t.Errorf("off twice: %v %v %v", got, changed, err)
	}

	if n := RecordRule(at["plain"]); n.SinceMs != now.UnixMilli() {
		t.Errorf("since %d", n.SinceMs)
	}

	// By another name of the folder.
	link := filepath.Join(filepath.Dir(at["plain"]), "link")
	if err := os.Symlink(at["sub"], link); err != nil {
		t.Fatal(err)
	}

	if RecordRule(link).Project == "" {
		t.Error("a symbolic link gets out of the project")
	}

	if runtime.GOOS == "darwin" && RecordRule(strings.ToUpper(at["plain"])).Project == "" {
		t.Error("another case gets out of the project")
	}

	// "on" takes off each entry that covers the folder.
	if got, changed, err := SetProjectRecord(at["sub"], true, now); err != nil || !changed || len(got) != 2 || RecordRule(at["sub"]).Project != "" {
		t.Errorf("on: %v %v %v", got, changed, err)
	}

	if _, changed, err := SetProjectRecord(at["sub"], true, now); err != nil || changed {
		t.Errorf("on twice: %v %v", changed, err)
	}
}

// A list that nobody can read: no project may be recorded, and the list is not
// written over.
func TestAListThatCannotBeRead(t *testing.T) {
	at := places(t)
	if err := os.MkdirAll(filepath.Dir(RecordList()), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, text := range []string{"", "{", "{}", "null", `{"project":{}}`, `{"projects":["x"]}`} {
		if err := os.WriteFile(RecordList(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}

		if RecordRule(at["other"]).Project != RecordList() || !StillNotRecorded("/any") {
			t.Errorf("%q: %+v", text, RecordRule(at["other"]))
		}

		for _, on := range []bool{true, false} {
			if _, _, err := SetProjectRecord(at["repo"], on, time.Now()); err == nil {
				t.Errorf("%q was written over", text)
			}
		}
	}
}

// A worktree that lost its .git file, or has another one, is still the folder
// where the user said it.
func TestAWorktreeWithoutItsGitFile(t *testing.T) {
	at := places(t)
	if _, _, err := SetProjectRecord(at["tree-a"], false, time.Now()); err != nil {
		t.Fatal(err)
	}

	dotGit := filepath.Join(at["tree-a"], ".git")
	for _, text := range []string{"", "junk", "gitdir: /nowhere/.git/worktrees/x"} {
		if err := os.WriteFile(dotGit, []byte(text), 0o600); err != nil || RecordRule(at["tree-a"]).Project == "" {
			t.Errorf("%q: the worktree may be recorded (%v)", text, err)
		}
	}

	if err := os.Remove(dotGit); err != nil || RecordRule(at["tree-a"]).Project == "" {
		t.Errorf("no .git: the worktree may be recorded (%v)", err)
	}
}

func TestAnEntryCannotCoverEverything(t *testing.T) {
	at := places(t)
	home := filepath.Dir(at["repo"])
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(at["other"], ".git"), []byte("gitdir: /worktrees/x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{"/", home, filepath.Dir(home), at["other"]} {
		if got, _, err := SetProjectRecord(dir, false, time.Now()); err == nil {
			t.Errorf("%s: %v is on the list", dir, got)
		}
	}

	if RecordRule(at["plain"]).Project != "" {
		t.Error("a refused entry is on the list")
	}
}

// One folder, its accent written in two ways.
func TestAnAccentInTheName(t *testing.T) {
	at := places(t)
	one, two := filepath.Join(at["plain"], "caf\u00e9"), filepath.Join(at["plain"], "cafe\u0301")
	if err := os.Mkdir(one, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(two); err != nil {
		t.Skip("this disk keeps them apart")
	}

	if _, _, err := SetProjectRecord(one, false, time.Now()); err != nil || RecordRule(two).Project == "" {
		t.Errorf("the other name gets out of the project (%v)", err)
	}
}

// git itself does not see the file any more, from the checkout and from its
// linked worktree, and what the person wrote in the list stays.
func TestExcludeFromGit(t *testing.T) {
	dir := t.TempDir()
	main, tree := filepath.Join(dir, "main"), filepath.Join(dir, "tree")
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}

	git(t, main, "init", "-q")
	git(t, main, "commit", "-q", "--allow-empty", "-m", "one")
	git(t, main, "worktree", "add", "-q", tree)
	list := filepath.Join(main, ".git", "info", "exclude")
	if err := os.WriteFile(list, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, root := range []string{tree, main, main} {
		if err := ExcludeFromGit(root, ".parley-profile"); err != nil {
			t.Fatal(err)
		}
	}

	if b, _ := os.ReadFile(list); string(b) != "mine\n.parley-profile\n" {
		t.Errorf("the list is %q", b)
	}

	for _, root := range []string{main, tree} {
		if err := os.WriteFile(filepath.Join(root, ".parley-profile"), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		if out, err := exec.Command("git", "-C", root, "status", "--porcelain").CombinedOutput(); err != nil || len(out) != 0 {
			t.Errorf("git sees %q (%v)", out, err)
		}
	}

	if err := ExcludeFromGit(dir, ".parley-profile"); err != nil || InGit(dir) || !InGit(tree) {
		t.Errorf("outside a checkout: %v", err)
	}
}
