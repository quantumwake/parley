package plugin

// features.go — the switches for paths that are new, optional, and can be
// mixed with each other.
//
// Problem: optional paths need to be tried one at a time without changing
// the default. Decision: each is a named feature that `parley enable` and
// `parley disable` switch.
//
// So: every new path started OFF, and each one is independent — turning
// the doorbell on says nothing about the route cache. A feature nobody has
// heard of behaves as if it were not there.
//
// Since 2026-10-13 the doorbell, the route cache and the ticket cache are
// ON unless a machine turns them off: they had run on the maintainers'
// machines since v0.3.5x. A feature
// still carries its own default, and a new one still starts off.
//
// The one exception is upgrade-check (update.go), ON from the start: the
// point is that machines hear about a new
// release, and a check that starts off reaches nobody. It only reads a
// public release list and prints; it never changes the machine.
//
// Five places can say, in order, so an operator can override a machine, a
// project can set the same answer for every agent in it, and a test can
// override everything:
//
//	PARLEY_FEATURES=doorbell,route-cache        the environment wins
//	.parley-features in the project              what `--project` writes
//	~/.statefs-ai/config.json "features"         what `parley enable` writes
//	~/.statefs-ai/config.json "features_off"     what `parley disable` writes
//	(nothing)                                    the feature's Default
//
// The project file is found by the same walk as .parley-scope (pkg/scope):
// the directory, then up to the git root, then the main checkout of a
// linked worktree. A file that another user owns is not read on the walk.

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/quantumwake/parley/pkg/profile"
)

// Feature is one switchable path. A new one is added here and nowhere
// else, so `parley features` can list them with what they do.
type Feature struct {
	Name    string
	What    string
	Default bool // on for a machine that has said nothing
	// Project: a project file may set it. A feature that one process
	// serves for the whole machine (the doorbell's poller, the session
	// daemon, the daily check) cannot differ by project, so a project rule
	// for it is refused rather than shown as on and not obeyed.
	Project bool
}

// Features is every switch parley knows, in the order `parley features`
// prints them.
// A feature is listed only once something READS it: a switch that
// consults nothing makes `parley enable` report success and change
// nothing, which is worse than not offering it.
var Features = []Feature{
	{"doorbell", "wake on a post instead of polling every two seconds (needs a member that serves the live tail)", true, false},
	{"route-cache", "remember which member serves a conversation, so a command does not ask the directory first", true, true},
	{"ticket-cache", "reuse a grant ticket until it expires, instead of minting one per command", true, true},
	{"daemon-relay", "a short command reuses the session daemon's open connection to the member, through a local socket (leave off)", false, false},
	{"upgrade-check", "once a day, ask GitHub whether a newer parley is released and say so (never upgrades by itself)", true, false},
	{BackgroundFeature, "parley bg: agents with no terminal, which a post wakes, with your own claude login", false, false},
	{SteFeature, "agents write their parley posts in ASD-STE100 Simplified Technical English (best set per project)", false, true},
}

// GitHubGateFeature is the old name of the github gate, which was a feature
// before `parley gates` (commandgates.go). It is no feature now: parley enable and
// parley disable take it and change the gate.
const GitHubGateFeature = "github-gate"

// BackgroundFeature is the name of the switch of background agents (parley bg).
const BackgroundFeature = "bg-agents"

// SteFeature is the name of the writing standard switch (ste.go).
const SteFeature = "ste"

// ProjectFeaturesFile is the project's feature file, one "<name> on|off"
// a line. A project commits it so every agent there gets the same answer.
const ProjectFeaturesFile = ".parley-features"

// FeatureSource says which switch decided a feature.
type FeatureSource string

// The switches, the strongest first.
const (
	FromEnv     FeatureSource = "PARLEY_FEATURES"
	FromProject FeatureSource = "project"
	FromMachine FeatureSource = "machine"
	FromDefault FeatureSource = "default"
)

// FeatureState is a feature's answer in one directory, and why.
type FeatureState struct {
	On     bool
	Source FeatureSource
	Path   string // the project file that decided; "" otherwise
}

// KnownFeature reports whether name is a feature parley has, so `enable`
// can refuse a typo rather than write it into the config and do nothing.
func KnownFeature(name string) bool {
	return slices.ContainsFunc(Features, func(f Feature) bool { return f.Name == name })
}

// UnknownFeatures answers the names in a PARLEY_FEATURES value that
// parley does not have, so a caller can say so: the variable is the whole
// answer, which makes a typo in it a silent switch-off of everything.
func UnknownFeatures(raw string) []string {
	var out []string
	for _, name := range splitFeatures(raw) {
		if !KnownFeature(name) && name != GitHubGateFeature {
			out = append(out, name)
		}
	}

	return out
}

// Enabled reports whether a feature is on for this process, in the
// directory of the hook's session or else the working directory.
//
// PARLEY_FEATURES, when set, is the WHOLE answer: it names every feature
// that is on, so a test or an operator can turn one on without touching
// the config, and can turn everything off with an empty value.
func Enabled(env Env, name string) bool {
	return FeatureAt(env, hintedCWD(), name).On
}

// FeatureAt is a feature's answer in dir, and the switch that decided. An
// empty dir reads no project file.
func FeatureAt(env Env, dir, name string) FeatureState {
	if raw, ok := os.LookupEnv("PARLEY_FEATURES"); ok {
		return FeatureState{On: slices.Contains(splitFeatures(raw), name), Source: FromEnv}
	}

	if dir != "" && ProjectFeature(name) {
		if path, ok := profile.ProjectFileFor(dir, ProjectFeaturesFile); ok {
			rules, _ := ReadProjectFeatures(path)
			if on, said := rules[name]; said {
				return FeatureState{On: on, Source: FromProject, Path: path}
			}
		}
	}

	switch {
	case slices.Contains(env.Features, name):
		return FeatureState{On: true, Source: FromMachine}
	case slices.Contains(env.FeaturesOff, name):
		return FeatureState{On: false, Source: FromMachine}
	}

	return FeatureState{On: DefaultOn(name), Source: FromDefault}
}

// ProjectFeature reports whether a project file may set the feature.
func ProjectFeature(name string) bool {
	i := slices.IndexFunc(Features, func(f Feature) bool { return f.Name == name })
	return i >= 0 && Features[i].Project
}

// ProjectFeaturesPath is the project file that applies in dir, or "".
func ProjectFeaturesPath(dir string) string {
	if dir == "" {
		return ""
	}

	path, _ := profile.ProjectFileFor(dir, ProjectFeaturesFile)
	return path
}

// ReadProjectFeatures reads a project file. It answers the rules it can
// use and one problem for each line it cannot: an unknown name, or a word
// that is not on or off. A line it cannot use changes nothing.
func ReadProjectFeatures(path string) (map[string]bool, []string) {
	f, err := os.Open(path)
	if err != nil {
		return nil, []string{err.Error()}
	}
	defer f.Close()

	rules := map[string]bool{}
	var problems []string
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line, _, _ := strings.Cut(sc.Text(), "#")
		fields := strings.Fields(strings.ToLower(line))
		if len(fields) == 0 {
			continue
		}

		if len(fields) != 2 || (fields[1] != "on" && fields[1] != "off") {
			problems = append(problems, fmt.Sprintf("line %d: %q is not \"<feature> on\" or \"<feature> off\"", n, strings.TrimSpace(line)))
			continue
		}

		if fields[0] == GitHubGateFeature {
			problems = append(problems, fmt.Sprintf("line %d: a project cannot change a gate; a person does it with `parley gates`", n))
			continue
		}

		if !KnownFeature(fields[0]) {
			problems = append(problems, fmt.Sprintf("line %d: no feature called %q", n, fields[0]))
			continue
		}

		if !ProjectFeature(fields[0]) {
			problems = append(problems, fmt.Sprintf("line %d: %s is for the whole machine; set it with `parley enable` or `parley disable`", n, fields[0]))
			continue
		}

		rules[fields[0]] = fields[1] == "on"
	}

	return rules, problems
}

// SetProjectFeature writes "<name> on|off" in the project file at the
// project root of dir (profile.ProjectRoot), the same place as
// .parley-scope. Other lines and comments stay. It answers the file and
// whether it changed.
func SetProjectFeature(dir, name string, on bool) (path string, changed bool, err error) {
	path = filepath.Join(profile.ProjectRoot(dir), ProjectFeaturesFile)
	if !ProjectFeature(name) {
		return path, false, fmt.Errorf("%s is for the whole machine, so a project cannot set it: use `parley enable %s` or `parley disable %s`", name, name, name)
	}

	word := "off"
	if on {
		word = "on"
	}

	want := name + " " + word
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return path, false, err
	}

	var lines []string
	if len(b) > 0 {
		lines = strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	}

	found := false
	drop := map[int]bool{}
	for i, l := range lines {
		body, _, _ := strings.Cut(l, "#")
		fields := strings.Fields(strings.ToLower(body))
		if len(fields) == 0 || fields[0] != name {
			continue
		}

		if found {
			drop[i], changed = true, true // a second line for the same name goes: one line, one answer
			continue
		}

		found = true
		if strings.Join(fields, " ") == want {
			continue
		}

		lines[i], changed = want, true
	}

	if !found {
		if len(lines) == 0 {
			lines = append(lines, "# parley features for this project (`parley features` explains each one)")
		}

		lines, changed = append(lines, want), true
	}

	if !changed {
		return path, false, nil
	}

	var out []string
	for i, l := range lines {
		if !drop[i] {
			out = append(out, l)
		}
	}

	return path, true, writeProjectFile(path, []byte(strings.Join(out, "\n")+"\n"), 0o644)
}

// writeProjectFile writes through a temp file and a rename, so a hook never
// reads half a file. The mode is 0644, not writeFileAtomic's 0600: the
// file is meant to be committed and read by everyone in the project.
func writeProjectFile(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".parley-features-*")
	if err != nil {
		return err
	}

	tmp := f.Name()
	defer os.Remove(tmp) // a no-op once the rename has moved it

	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}

	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}

// featureOn is the config's answer: turned on, turned off, or the
// feature's own default when this machine has said nothing.
func featureOn(name string, on, off []string) bool {
	switch {
	case slices.Contains(on, name):
		return true
	case slices.Contains(off, name):
		return false
	}

	return DefaultOn(name)
}

// DefaultOn reports a feature's default, false for a name parley does
// not have.
func DefaultOn(name string) bool {
	i := slices.IndexFunc(Features, func(f Feature) bool { return f.Name == name })
	return i >= 0 && Features[i].Default
}

// splitFeatures parses a comma or space separated list, ignoring case and
// blanks, so "doorbell, route-cache" and "DOORBELL route-cache" both work.
func splitFeatures(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.ToLower(strings.TrimSpace(f)); f != "" {
			out = append(out, f)
		}
	}

	return out
}

// SetFeature turns one feature on or off in the config and saves it. It
// answers whether anything changed, so `parley enable` can say "already on"
// rather than pretending it did something.
func SetFeature(name string, on bool) (changed bool, err error) {
	// Not LoadConfig: that answers an empty config for a file it could not
	// parse, and saving over one would throw away the directory and the
	// identity while reporting success.
	c, err := ReadConfig()
	if err != nil {
		return false, err
	}

	if featureOn(name, c.Features, c.FeaturesOff) == on {
		return false, nil
	}

	// One list or the other, never both. A switch away from the default is
	// written down by name, so a later change of default does not undo
	// what this machine asked for.
	drop := func(list []string) []string {
		return slices.DeleteFunc(list, func(f string) bool { return f == name })
	}
	c.Features, c.FeaturesOff = drop(c.Features), drop(c.FeaturesOff)
	if on {
		c.Features = append(c.Features, name)
	} else {
		c.FeaturesOff = append(c.FeaturesOff, name)
	}

	slices.Sort(c.Features)
	slices.Sort(c.FeaturesOff)
	return true, SaveConfig(c)
}
