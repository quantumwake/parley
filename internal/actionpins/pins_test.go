// Package actionpins checks the GitHub workflows of this repository.
package actionpins

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	uses   = regexp.MustCompile(`^\s*(?:-\s+)?(?:\{.*[\s,{])?["']?uses["']?\s*:\s*(.*)$`)
	pinned = regexp.MustCompile(`^[\w.-]+/[\w./-]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$`)
)

// unpinned answers the actions of a workflow that are not named by a full
// commit with the version in a comment. A tag can be moved to other code. A
// step in braces has no place for the comment, so it is never a pin.
// An action in this repository (./path) is of the same commit already.
func unpinned(workflow string) []string {
	var out []string
	for _, line := range strings.Split(workflow, "\n") {
		m := uses.FindStringSubmatch(line)
		if m == nil {
			continue
		}

		if ref := strings.TrimSpace(m[1]); !strings.HasPrefix(ref, "./") && !pinned.MatchString(ref) {
			out = append(out, ref)
		}
	}

	return out
}

func TestEachActionIsPinnedToACommit(t *testing.T) {
	files, err := filepath.Glob("../../.github/workflows/*.y*ml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows found: %v", err)
	}

	// An action of this repository can use other actions.
	err = filepath.WalkDir("../../.github/actions", func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // there is none today
		}

		if err == nil && !d.IsDir() && strings.Contains(filepath.Ext(path), "ml") {
			files = append(files, path)
		}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}

		for _, ref := range unpinned(string(raw)) {
			t.Errorf("%s: %q: name the action by its full commit, then \"# v1.2.3\"", filepath.Base(f), ref)
		}
	}
}

func TestATagABranchAndAShortCommitAreNotPins(t *testing.T) {
	sha := strings.Repeat("a1", 20)
	for line, want := range map[string]bool{
		"      - uses: actions/checkout@" + sha + " # v4.4.0": true,
		"        uses: a/b/sub@" + sha + " # v1.0.0":          true,
		"      - uses: ./.github/actions/x":                   true,
		"      - uses: actions/checkout@v4":                   false,
		"      - uses: actions/checkout@main":                 false,
		"      - uses: actions/checkout@" + sha[:7]:           false,
		"      - uses: actions/checkout@" + sha:               false,
		`      - "uses": actions/checkout@v4`:                 false,
		"        uses : actions/checkout@v4":                  false,
		"      - { uses: actions/checkout@v4 }":               false,
		"      - {name: x, uses: actions/checkout@v4}":        false,
		"      - { \"uses\": actions/checkout@v4 }":           false,
		"      - name: what an action uses":                   true,
	} {
		if got := len(unpinned(line)) == 0; got != want {
			t.Errorf("%q: pinned %v, want %v", line, got, want)
		}
	}
}
