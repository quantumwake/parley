package plugin

// commandgates.go keeps which gates of pkg/gate are on.
//
// A gate is not a feature. PARLEY_FEATURES is the whole answer for features,
// so a value for another one would turn a gate off with no word. And features
// are kept per profile, which a project or a variable can choose. A gate has one
// file for the machine, and only a person changes it.
//
// The guard is against mistakes: a program of the same user can write the file.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"

	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/profile"
)

// GatesFile is the file in the home of parley.
const GatesFile = "gates.json"

// CommandGate is one gate, for the lists.
type CommandGate struct {
	Name string
	What string
}

// CommandGates is each gate, in the order that `parley gates` prints.
var CommandGates = []CommandGate{
	{gate.GitHubGate, "gh, git, hub, and HTTP calls to GitHub: a merge, a release, a tag or a delete needs a person's yes, and other commands run from a safe list"},
	{gate.KubernetesGate, "kubectl and helm: they do not run, or only with a context that you allow. parley kind runs in each state"},
}

// The states of a gate.
const (
	GateOn       = "on"
	GateOff      = "off"
	GateContexts = "contexts" // kubernetes: on, and the contexts of the list run
)

type gatesFile struct {
	GitHub     string   `json:"github,omitempty"`
	Kubernetes string   `json:"kubernetes,omitempty"`
	Contexts   []string `json:"contexts,omitempty"`
}

// CommandGateState is the state of one gate, and what set it.
type CommandGateState struct {
	CommandGate
	State    string
	Contexts []string
	Source   string
}

// AccountHome is the home of the account that runs parley, whatever HOME and
// PARLEY_HOME say: a variable must not make a gate looser. Tests replace it.
var AccountHome = func() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}

	return u.HomeDir
}

// GatesPath is the file that `parley gates` writes.
func GatesPath() string { return filepath.Join(profile.Home(), GatesFile) }

func readGatesFile(path string) (gatesFile, error) {
	var f gatesFile
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}

	if err == nil {
		err = json.Unmarshal(b, &f)
	}

	if err == nil && !slices.Contains([]string{"", GateOn, GateOff}, f.GitHub) {
		err = fmt.Errorf("github is %q", f.GitHub)
	}

	if err == nil && !slices.Contains([]string{"", GateOn, GateOff, GateContexts}, f.Kubernetes) {
		err = fmt.Errorf("kubernetes is %q", f.Kubernetes)
	}

	if err != nil {
		return f, fmt.Errorf("%s cannot be read (%w), so each gate is on. Correct it or delete it", path, err)
	}

	return f, nil
}

// ReadGates is what the gate obeys now, and the same as a list. It is read
// again for each command. A file that cannot be read turns each gate on.
func ReadGates(env Env) (gate.Gates, []CommandGateState) {
	path := GatesPath()
	f, err := readGatesFile(path)
	github := CommandGateState{CommandGate: CommandGates[0], State: f.GitHub, Source: path}
	kube := CommandGateState{CommandGate: CommandGates[1], State: f.Kubernetes, Contexts: f.Contexts, Source: path}
	if github.State == "" {
		github.State, github.Source = GateOff, "default"
		// Where `parley enable github-gate` kept it before parley gates.
		if slices.Contains(env.Features, GitHubGateFeature) {
			github.State, github.Source = GateOn, "parley enable "+GitHubGateFeature
		}
	}

	if kube.State == "" {
		kube.State, kube.Source = GateOn, "default"
	}

	// HOME or PARLEY_HOME can point somewhere else. The stricter answer wins.
	if home := AccountHome(); err == nil && home != "" && !samePath(filepath.Join(home, ".parley"), profile.Home()) {
		path := filepath.Join(home, ".parley", GatesFile)
		var own gatesFile
		if own, err = readGatesFile(path); err == nil {
			if own.GitHub == GateOn && github.State != GateOn {
				github.State, github.Source = GateOn, path
			}

			tightenKube(&kube, own, path)
		}
	}

	if raw := os.Getenv("PARLEY_FEATURES"); github.State != GateOn && slices.Contains(splitFeatures(raw), GitHubGateFeature) {
		github.State, github.Source = GateOn, "PARLEY_FEATURES"
	}

	if kube.State == GateContexts && len(kube.Contexts) == 0 {
		kube.State = GateOn
	}

	if kube.State != GateContexts {
		kube.Contexts = nil
	}

	if err != nil {
		github.State, github.Source = GateOn, err.Error()
		kube.State, kube.Source, kube.Contexts = GateOn, err.Error(), nil
		return gate.Gates{Broken: err.Error()}, []CommandGateState{github, kube}
	}

	return gate.Gates{GitHubOff: github.State == GateOff, KubernetesOff: kube.State == GateOff, Contexts: kube.Contexts}, []CommandGateState{github, kube}
}

// tightenKube makes kube as strict as own, the file of the account.
func tightenKube(kube *CommandGateState, own gatesFile, path string) {
	switch own.Kubernetes {
	case GateOff:
	case GateContexts:
		if kube.State == GateOff {
			kube.State, kube.Contexts, kube.Source = GateContexts, own.Contexts, path
		} else if kube.State == GateContexts {
			kube.Contexts = slices.DeleteFunc(slices.Clone(kube.Contexts), func(c string) bool { return !slices.Contains(own.Contexts, c) })
		}
	default:
		if kube.State != GateOn {
			kube.State, kube.Source = GateOn, path
		}
	}
}

func samePath(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}

	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

// ErrGateIsForAPerson is the answer to an agent that changes a gate.
var ErrGateIsForAPerson = errors.New("a gate is for a person to change, and this is an agent session: ask your user to run it in their own terminal")

// SetGate turns a gate on or off for the machine.
func SetGate(name string, on bool) error {
	state := GateOff
	if on {
		state = GateOn
	}

	return changeGates(func(f *gatesFile) error {
		switch name {
		case gate.GitHubGate:
			f.GitHub = state
		case gate.KubernetesGate:
			f.Kubernetes, f.Contexts = state, nil
		default:
			return fmt.Errorf("no gate called %q; the gates are %s and %s", name, gate.GitHubGate, gate.KubernetesGate)
		}

		return nil
	})
}

// AllowContexts lets kubectl and helm run with these contexts too.
func AllowContexts(names []string) error {
	return changeGates(func(f *gatesFile) error {
		if len(names) == 0 {
			return errors.New("name a context: --context <name>")
		}

		if f.Kubernetes != GateContexts {
			f.Contexts = nil
		}

		for _, n := range names {
			if !gate.ContextName.MatchString(n) {
				return fmt.Errorf("%q is not a context that the gate can read: use letters, digits and . _ : / @ + -", n)
			}

			if !slices.Contains(f.Contexts, n) {
				f.Contexts = append(f.Contexts, n)
			}
		}

		slices.Sort(f.Contexts)
		f.Kubernetes = GateContexts
		return nil
	})
}

func changeGates(change func(*gatesFile) error) error {
	if AgentHost() != "" {
		return ErrGateIsForAPerson
	}

	path := GatesPath()
	f, err := readGatesFile(path)
	if err != nil {
		return err
	}

	if err := change(&f); err != nil {
		return err
	}

	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	return writeFileAtomic(path, append(b, '\n'))
}

// Word is the state in a few words.
func (s CommandGateState) Word() string {
	if s.State == GateContexts {
		return "on, but for " + strings.Join(s.Contexts, ", ")
	}

	return s.State
}
