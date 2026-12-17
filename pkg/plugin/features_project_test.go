package plugin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// noForcedFeatures makes the config, not PARLEY_FEATURES, decide.
func noForcedFeatures(t *testing.T) {
	t.Helper()
	t.Setenv("PARLEY_FEATURES", "")
	os.Unsetenv("PARLEY_FEATURES")
}

func writeProject(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ProjectFeaturesFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The order is the environment, then the project, then the machine, then
// the default. Each switch says which one decided.
func TestAProjectFileDecidesBetweenTheEnvironmentAndTheMachine(t *testing.T) {
	withConfig(t)
	noForcedFeatures(t)
	dir := t.TempDir()

	if st := FeatureAt(EnvFromProcess(), dir, SteFeature); st.On || st.Source != FromDefault {
		t.Fatalf("no switch: got %+v, want off by default", st)
	}

	if _, err := SetFeature(SteFeature, true); err != nil {
		t.Fatal(err)
	}

	if st := FeatureAt(EnvFromProcess(), dir, SteFeature); !st.On || st.Source != FromMachine {
		t.Fatalf("machine on: got %+v", st)
	}

	writeProject(t, dir, "ste off\n")
	st := FeatureAt(EnvFromProcess(), dir, SteFeature)
	if st.On || st.Source != FromProject || st.Path == "" {
		t.Fatalf("the project says off: got %+v", st)
	}

	t.Setenv("PARLEY_FEATURES", "ste")
	if st := FeatureAt(EnvFromProcess(), dir, SteFeature); !st.On || st.Source != FromEnv {
		t.Fatalf("PARLEY_FEATURES names it: got %+v", st)
	}
}

// A project file that does not name a feature leaves it to the machine.
func TestAProjectFileDecidesOnlyWhatItNames(t *testing.T) {
	withConfig(t)
	noForcedFeatures(t)
	dir := t.TempDir()
	writeProject(t, dir, "ste on\n")

	if st := FeatureAt(EnvFromProcess(), dir, "ticket-cache"); !st.On || st.Source != FromDefault {
		t.Fatalf("ticket-cache: got %+v, want on by default", st)
	}
}

// The doorbell's poller serves the whole machine. A project line for it is
// not obeyed, so it is not shown as obeyed either: it is a problem.
func TestAProjectCannotSetAMachineWideFeature(t *testing.T) {
	withConfig(t)
	noForcedFeatures(t)
	dir := t.TempDir()
	writeProject(t, dir, "doorbell off\n")

	if st := FeatureAt(EnvFromProcess(), dir, "doorbell"); !st.On || st.Source != FromDefault {
		t.Fatalf("doorbell: got %+v, want on by default", st)
	}

	_, problems := ReadProjectFeatures(filepath.Join(dir, ProjectFeaturesFile))
	if len(problems) != 1 || !strings.Contains(problems[0], "whole machine") {
		t.Fatalf("problems = %q", problems)
	}

	if _, _, err := SetProjectFeature(dir, "doorbell", false); err == nil {
		t.Fatal("SetProjectFeature wrote a machine-wide feature")
	}
}

// A line the file cannot use is reported and changes nothing.
func TestTheProjectFileReportsWhatItCannotUse(t *testing.T) {
	dir := t.TempDir()
	writeProject(t, dir, "# comment\n\nste on   # trailing\nnosuch on\nroute-cache maybe\nTICKET-CACHE OFF\n")
	rules, problems := ReadProjectFeatures(filepath.Join(dir, ProjectFeaturesFile))

	if len(rules) != 2 || !rules["ste"] || rules["ticket-cache"] {
		t.Fatalf("rules = %v", rules)
	}

	if len(problems) != 2 || !strings.Contains(problems[0], "nosuch") || !strings.Contains(problems[1], "maybe") {
		t.Fatalf("problems = %q", problems)
	}
}

// SetProjectFeature changes one line, keeps the comments, and writes at the
// git root, where a subdirectory and a worktree find it.
func TestSetProjectFeatureKeepsTheRestOfTheFile(t *testing.T) {
	root := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}

	sub := filepath.Join(root, "pkg", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	writeProject(t, root, "# ours\nste off\nticket-cache on\nste on\n")
	path, changed, err := SetProjectFeature(sub, SteFeature, true)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}

	real, _ := filepath.EvalSymlinks(root)
	if path != filepath.Join(real, ProjectFeaturesFile) {
		t.Fatalf("written at %s, want the git root %s", path, real)
	}

	b, _ := os.ReadFile(path)
	if got, want := string(b), "# ours\nste on\nticket-cache on\n"; got != want {
		t.Fatalf("file:\n%s\nwant:\n%s", got, want)
	}

	if _, changed, _ := SetProjectFeature(sub, SteFeature, true); changed {
		t.Fatal("a second identical write reported a change")
	}

	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v, want 0644: the file is meant to be committed", fi.Mode().Perm())
	}
}

// A new file starts with a comment that says what it is.
func TestANewProjectFileSaysWhatItIs(t *testing.T) {
	dir := t.TempDir()
	path, changed, err := SetProjectFeature(dir, SteFeature, true)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}

	b, _ := os.ReadFile(path)
	if !strings.HasPrefix(string(b), "# parley features") || !strings.HasSuffix(string(b), "\nste on\n") {
		t.Fatalf("file:\n%s", b)
	}
}

// With ste on, session start gives the agent the rules and names the
// switch. With it off, session start says nothing about it.
func TestSteGivesTheRulesAtSessionStartOnlyWhenOn(t *testing.T) {
	withConfig(t)
	noForcedFeatures(t)
	dir := t.TempDir()
	t.Chdir(dir)

	if got := steContext(EnvFromProcess()); got != "" {
		t.Fatalf("ste off, but session start says %q", got)
	}

	writeProject(t, dir, "ste on\n")
	got := steContext(EnvFromProcess())
	for _, want := range []string{"ASD-STE100", "20 words", "active voice", "not to your replies to the user", ProjectFeaturesFile} {
		if !strings.Contains(got, want) {
			t.Fatalf("session start %q does not say %q", got, want)
		}
	}
}

// Every feature has a guide. Its diagram fits a narrow terminal, and the
// page it names exists.
func TestEveryFeatureHasAGuide(t *testing.T) {
	for _, f := range Features {
		g, ok := FeatureGuides[f.Name]
		if !ok || len(g.About) == 0 || g.Diagram == "" || g.Docs == "" {
			t.Fatalf("%s has no full guide: %+v", f.Name, g)
		}

		for _, l := range strings.Split(g.Diagram, "\n") {
			if utf8.RuneCountInString(l) > 62 {
				t.Fatalf("%s: diagram line is %d columns: %q", f.Name, utf8.RuneCountInString(l), l)
			}

			for _, r := range l {
				if r > 127 {
					t.Fatalf("%s: diagram has %q, which is not ASCII", f.Name, r)
				}
			}
		}

		if _, err := os.Stat(filepath.Join("..", "..", g.Docs)); err != nil {
			t.Fatalf("%s: docs page %s: %v", f.Name, g.Docs, err)
		}
	}

	if len(FeatureGuides) != len(Features) {
		t.Fatalf("%d guides for %d features", len(FeatureGuides), len(Features))
	}
}

// The TUI and docs/guides/04_features.md show the same diagrams, and the
// page has a section for each feature.
func TestTheFeaturesPageMatchesTheGuides(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "guides", "04_features.md"))
	if err != nil {
		t.Fatal(err)
	}

	page := string(b)
	for _, f := range Features {
		if !strings.Contains(page, "\n## "+f.Name+"\n") {
			t.Fatalf("the page has no section ## %s", f.Name)
		}

		if !strings.Contains(page, "```\n"+FeatureGuides[f.Name].Diagram+"\n```") {
			t.Fatalf("the page does not hold the diagram of %s as the TUI shows it", f.Name)
		}
	}
}
