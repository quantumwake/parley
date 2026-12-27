package main

// features.go — `parley features`, `parley enable`, `parley disable`.
//
// Problem: optional paths need to be tried one at a time without changing
// the default. Decision: each is a named feature that `parley enable` and
// `parley disable` switch.
//
// So the command says three things and no more: what exists, what it does,
// and whether it is on here. Turning one on is one word, turning it off is
// the same word, and a name parley does not know is refused rather than
// written into the config where it would sit doing nothing.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/quantumwake/parley/pkg/plugin"
)

func cmdFeatures(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("parley features takes no arguments; use `parley enable <name>` or `parley disable <name>`")
	}

	return printFeatures(os.Stdout, plugin.EnvFromProcess(), mustGetwd())
}

// printFeatures lists each feature, its answer here, and the switch that
// decided it.
func printFeatures(w io.Writer, env plugin.Env, dir string) error {
	forced, override := os.LookupEnv("PARLEY_FEATURES")

	fmt.Fprintln(w, "Optional paths. Each has its own default; `parley enable` and `parley disable` override it.")
	fmt.Fprintln(w)
	for _, f := range plugin.Features {
		st := plugin.FeatureAt(env, dir, f.Name)
		state := "off"
		if st.On {
			state = "ON"
		}

		def := "default off"
		if f.Default {
			def = "default on"
		}

		fmt.Fprintf(w, "  %-14s %-3s  %-16s %-11s  %s\n", f.Name, state, "by "+string(st.Source), def, f.What)
	}

	fmt.Fprintln(w)
	if override {
		fmt.Fprintf(w, "PARLEY_FEATURES=%q is set, so it decides for this process; the project file and the config are ignored.\n", forced)
		if unknown := plugin.UnknownFeatures(forced); len(unknown) > 0 {
			// A typo there is a silent switch-off of everything, because
			// the variable is the whole answer. The CLI refuses a typo;
			// the environment cannot, so it is at least named here.
			fmt.Fprintf(w, "  it names %s, which parley does not have — check the spelling, or everything is off.\n", strings.Join(unknown, ", "))
		}

		return nil
	}

	if path := plugin.ProjectFeaturesPath(dir); path != "" {
		fmt.Fprintf(w, "Project file: %s\n", path)
		_, problems := plugin.ReadProjectFeatures(path)
		for _, p := range problems {
			fmt.Fprintf(w, "  ignored: %s\n", p)
		}

		fmt.Fprintln(w)
	}

	fmt.Fprintf(w, "  parley enable <name>              turn one on for this machine (%s)\n", plugin.ConfigPath())
	fmt.Fprintln(w, "  parley disable <name>             turn it off again")
	fmt.Fprintf(w, "  parley enable <name> --project    turn one on for this project (%s; commit it to share)\n", plugin.ProjectFeaturesFile)
	fmt.Fprintln(w, "  PARLEY_FEATURES=a,b               decide for one process, ignoring the project file and the config")
	fmt.Fprintln(w, "  parley tui, tab 4 (SETTINGS)      the same switches, with what each one does")
	return nil
}

// cmdEnableFeature is both `enable` and `disable`: the same word, the same
// checks, one boolean apart.
func cmdEnableFeature(args []string, on bool) error {
	verb := "enable"
	if !on {
		verb = "disable"
	}

	// --project with no name is where parley is on (scope.go). With a name
	// it is that feature for this project.
	args, project := projectFlag(args)
	if project && len(args) == 0 {
		return setProjectScope(os.Stdout, mustGetwd(), on)
	}

	if len(args) != 1 {
		return fmt.Errorf("parley %s <name>: one feature at a time (`parley features` lists them)", verb)
	}

	name := strings.ToLower(strings.TrimSpace(args[0]))
	if name == plugin.GitHubGateFeature {
		if project {
			return errors.New("a project cannot change a gate: a person runs `parley gates on github` or `parley gates off github`")
		}

		return oldGateSwitch(os.Stdout, on)
	}

	if !plugin.KnownFeature(name) {
		return fmt.Errorf("parley %s: no feature called %q (`parley features` lists them)", verb, name)
	}

	if project {
		return setProjectFeature(os.Stdout, mustGetwd(), name, on)
	}

	if err := notForAgent("a feature of this machine or profile"); err != nil {
		if plugin.ProjectFeature(name) {
			return fmt.Errorf("%w. For this project: parley %s %s --project", err, verb, name)
		}

		return err
	}

	changed, err := plugin.SetFeature(name, on)
	if err != nil {
		return err
	}

	if !changed {
		fmt.Printf("%s was already %s.\n", name, state(on))
		return nil
	}

	fmt.Printf("%s is %s for this machine.\n", name, state(on))
	if _, override := os.LookupEnv("PARLEY_FEATURES"); override {
		fmt.Println("note: PARLEY_FEATURES is set in this shell, and it decides for a process that has it — unset it to see the config take effect.")
	}

	if name == "doorbell" {
		// A running wait started its tails once and keeps doing whatever
		// it was doing until it returns — true on the way in AND out.
		fmt.Println("restart any `parley wait` for it to take effect.")
	}

	return nil
}

// setProjectFeature is `parley enable|disable <name> --project`.
func setProjectFeature(w io.Writer, dir, name string, on bool) error {
	path, changed, err := plugin.SetProjectFeature(dir, name, on)
	if err != nil {
		return err
	}

	if !changed {
		fmt.Fprintf(w, "%s was already %s for this project (%s).\n", name, state(on), path)
	} else {
		fmt.Fprintf(w, "%s is %s for this project: %s\n", name, state(on), path)
		fmt.Fprintln(w, "Commit the file to give every agent in the repository the same answer.")
	}

	if _, override := os.LookupEnv("PARLEY_FEATURES"); override {
		fmt.Fprintln(w, "note: PARLEY_FEATURES is set in this shell, and it decides for a process that has it.")
	}

	if g, ok := plugin.FeatureGuides[name]; ok && g.After != "" {
		fmt.Fprintln(w, g.After)
	}

	return nil
}

func state(on bool) string {
	if on {
		return "on"
	}

	return "off"
}

// mustGetwd is the working directory, or "." when it cannot be read.
func mustGetwd() string {
	cwd, err := os.Getwd()
	if err != nil {
		return "."
	}

	return cwd
}
