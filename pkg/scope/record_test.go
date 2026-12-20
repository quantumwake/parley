package scope

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheRecordingRuleOfAProject(t *testing.T) {
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}

	sub, other := filepath.Join(root, "repo", "web"), filepath.Join(root, "other")
	for _, d := range []string{sub, other, filepath.Join(root, "repo", ".git")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	want := filepath.Join(root, "repo", RecordFile)
	path, changed, err := SetProjectRecord(sub, false)
	if err != nil || !changed || path != want || RecordRule(sub) != want || RecordRule(other) != "" {
		t.Fatalf("off: %s %v %v; rule %q, elsewhere %q", path, changed, err, RecordRule(sub), RecordRule(other))
	}

	if _, changed, _ := SetProjectRecord(sub, false); changed {
		t.Error("off twice is a change")
	}

	if !At(sub).On {
		t.Error("the recording rule turned parley off")
	}

	// What is not a clear "on" is off.
	if err := os.WriteFile(want, []byte("onn"), 0o600); err != nil || RecordRule(sub) == "" {
		t.Errorf("a rule that nobody can read lets parley record (%v)", err)
	}

	for _, first := range []bool{true, false} {
		if _, changed, err := SetProjectRecord(sub, true); err != nil || changed != first || RecordRule(sub) != "" {
			t.Errorf("on: changed %v %v, rule %q", changed, err, RecordRule(sub))
		}
	}

	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Error("on left the file")
	}

	// A linked worktree reads the rule of the main checkout, and can have its
	// own.
	tree := filepath.Join(root, "tree")
	gitdir := filepath.Join(root, "repo", ".git", "worktrees", "tree")
	for _, d := range []string{tree, gitdir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(tree, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := SetProjectRecord(sub, false); err != nil || RecordRule(tree) != want {
		t.Fatalf("the worktree: %q, %v", RecordRule(tree), err)
	}

	if _, _, err := SetProjectRecord(tree, true); err != nil || RecordRule(tree) != "" || RecordRule(sub) != want {
		t.Errorf("on in the worktree: %q, main %q, %v", RecordRule(tree), RecordRule(sub), err)
	}
}
