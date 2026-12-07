package scope

import (
	"os"
	"path/filepath"
	"testing"
)

// tree is a temp machine: a parley home, a git repository with a nested
// subdirectory, a linked worktree of it, and a plain directory outside any
// repository.
type tree struct {
	home, repo, sub, worktree, plain, plainSub string
}

func newTree(t *testing.T) tree {
	t.Helper()
	root := t.TempDir()
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r // macOS: /var is /private/var
	}

	tr := tree{
		home:     filepath.Join(root, "home", ".parley"),
		repo:     filepath.Join(root, "repo"),
		sub:      filepath.Join(root, "repo", "a", "b"),
		worktree: filepath.Join(root, "wt"),
		plain:    filepath.Join(root, "plain"),
		plainSub: filepath.Join(root, "plain", "x"),
	}
	for _, d := range []string{tr.home, filepath.Join(tr.repo, ".git", "worktrees", "wt"), tr.sub, tr.worktree, tr.plainSub} {
		mustMkdir(t, d)
	}

	mustWrite(t, filepath.Join(tr.worktree, ".git"), "gitdir: "+filepath.Join(tr.repo, ".git", "worktrees", "wt")+"\n")
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("PARLEY_HOME", tr.home)
	return tr
}

func mustMkdir(t *testing.T, d string) {
	t.Helper()
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAt is the whole rule: machine default (none, on, off) x project
// rule (none, on, off, nearer) x where the session starts (the rule's
// directory, a subdirectory, a worktree, outside a repository).
func TestAt(t *testing.T) {
	type rule struct{ dir, word string }
	cases := []struct {
		name    string
		machine string // "", "on", "off"
		rules   func(tree) []rule
		cwd     func(tree) string
		on      bool
		source  Source
		at      func(tree) string // the rule file that decided
	}{
		{"nothing set: on everywhere", "", nil, func(tr tree) string { return tr.sub }, true, SourceBuiltIn, nil},
		{"machine off, no rule", "off", nil, func(tr tree) string { return tr.sub }, false, SourceMachine, nil},
		{"machine on written by hand", "on", nil, func(tr tree) string { return tr.plain }, true, SourceMachine, nil},
		{"machine off, project on, at the root", "off",
			func(tr tree) []rule { return []rule{{tr.repo, "on"}} },
			func(tr tree) string { return tr.repo }, true, SourceProject, func(tr tree) string { return tr.repo }},
		{"machine off, project on, in a subdirectory", "off",
			func(tr tree) []rule { return []rule{{tr.repo, "on"}} },
			func(tr tree) string { return tr.sub }, true, SourceProject, func(tr tree) string { return tr.repo }},
		{"machine off, project on, in a linked worktree", "off",
			func(tr tree) []rule { return []rule{{tr.repo, "on"}} },
			func(tr tree) string { return tr.worktree }, true, SourceProject, func(tr tree) string { return tr.repo }},
		{"machine on, project off, in a subdirectory", "",
			func(tr tree) []rule { return []rule{{tr.repo, "off"}} },
			func(tr tree) string { return tr.sub }, false, SourceProject, func(tr tree) string { return tr.repo }},
		{"the nearest rule wins", "off",
			func(tr tree) []rule { return []rule{{tr.repo, "on"}, {filepath.Dir(tr.sub), "off"}} },
			func(tr tree) string { return tr.sub }, false, SourceProject, func(tr tree) string { return filepath.Dir(tr.sub) }},
		{"machine off, project on, a directory outside git", "off",
			func(tr tree) []rule { return []rule{{tr.plain, "on"}} },
			func(tr tree) string { return tr.plain }, true, SourceProject, func(tr tree) string { return tr.plain }},
		{"outside git a rule does not reach subdirectories", "off",
			func(tr tree) []rule { return []rule{{tr.plain, "on"}} },
			func(tr tree) string { return tr.plainSub }, false, SourceMachine, nil},
		{"a rule that says neither word is off", "",
			func(tr tree) []rule { return []rule{{tr.repo, "yes please"}} },
			func(tr tree) string { return tr.sub }, false, SourceProject, func(tr tree) string { return tr.repo }},
		{"a machine file that says neither word is off", "maybe", nil,
			func(tr tree) string { return tr.plain }, false, SourceMachine, nil},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr := newTree(t)
			if c.machine != "" {
				mustWrite(t, MachinePath(), c.machine+"\n")
			}

			if c.rules != nil {
				for _, r := range c.rules(tr) {
					mustWrite(t, filepath.Join(r.dir, ProjectFile), r.word+"\n")
				}
			}

			got := At(c.cwd(tr))
			if got.On != c.on || got.Source != c.source {
				t.Fatalf("At = %+v, want on=%v source=%q", got, c.on, c.source)
			}

			want := ""
			switch {
			case c.at != nil:
				want = filepath.Join(c.at(tr), ProjectFile)
			case c.source == SourceMachine:
				want = MachinePath()
			}

			if got.Path != want {
				t.Fatalf("decided by %q, want %q", got.Path, want)
			}
		})
	}
}

func TestSetMachine(t *testing.T) {
	newTree(t)
	if changed, err := SetMachine(true); err != nil || changed {
		t.Fatalf("on when already on: changed=%v err=%v", changed, err)
	}

	if changed, err := SetMachine(false); err != nil || !changed {
		t.Fatalf("off: changed=%v err=%v", changed, err)
	}

	if a := Machine(); a.On || a.Source != SourceMachine {
		t.Fatalf("after off: %+v", a)
	}

	if changed, err := SetMachine(false); err != nil || changed {
		t.Fatalf("off twice: changed=%v err=%v", changed, err)
	}

	if changed, err := SetMachine(true); err != nil || !changed {
		t.Fatalf("back on: changed=%v err=%v", changed, err)
	}

	if _, err := os.Stat(MachinePath()); !os.IsNotExist(err) {
		t.Fatalf("on leaves no machine file, got %v", err)
	}
}

func TestSetProjectWritesAtTheRepositoryRoot(t *testing.T) {
	tr := newTree(t)
	path, changed, err := SetProject(tr.sub, true)
	if err != nil || !changed {
		t.Fatalf("SetProject: changed=%v err=%v", changed, err)
	}

	if want := filepath.Join(tr.repo, ProjectFile); path != want {
		t.Fatalf("wrote %s, want %s", path, want)
	}

	if _, changed, _ := SetProject(tr.repo, true); changed {
		t.Fatal("the same rule twice is no change")
	}

	if _, changed, _ := SetProject(tr.repo, false); !changed {
		t.Fatal("on to off is a change")
	}

	removed, err := ClearProject(tr.sub)
	if err != nil || removed != path {
		t.Fatalf("ClearProject = %q, %v; want %q", removed, err, path)
	}

	if a := At(tr.sub); a.Source != SourceBuiltIn {
		t.Fatalf("after clear: %+v", a)
	}

	if removed, err := ClearProject(tr.sub); err != nil || removed != "" {
		t.Fatalf("clear with no rule = %q, %v", removed, err)
	}
}

func TestSetProjectOutsideGitWritesInTheDirectory(t *testing.T) {
	tr := newTree(t)
	path, _, err := SetProject(tr.plainSub, true)
	if err != nil {
		t.Fatal(err)
	}

	if want := filepath.Join(tr.plainSub, ProjectFile); path != want {
		t.Fatalf("wrote %s, want %s", path, want)
	}
}
