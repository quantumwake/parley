package main

// gates.go is `parley gates`: which checks stand before a command of an agent,
// and the switch of each.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/plugin"
)

const gatesUsage = "parley gates | parley gates on|off <github|kubernetes> | parley gates allow kubernetes --context <name>"

func cmdGates(args []string, w io.Writer) error {
	if len(args) == 0 {
		printGates(w, plugin.EnvFromProcess())
		return nil
	}

	_, before := plugin.ReadGates(plugin.EnvFromProcess())
	var err error
	switch args[0] {
	case "on", "off":
		if len(args) != 2 {
			return errors.New("usage: " + gatesUsage)
		}

		err = plugin.SetGate(strings.ToLower(args[1]), args[0] == "on")
	case "allow":
		if len(args) < 2 || strings.ToLower(args[1]) != gate.KubernetesGate {
			return errors.New("only the kubernetes gate has a list: parley gates allow kubernetes --context <name>")
		}

		var names []string
		fs := flag.NewFlagSet("gates allow", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.Func("context", "a context that kubectl and helm may use", func(s string) error { names = append(names, s); return nil })
		if err := fs.Parse(args[2:]); err != nil || fs.NArg() > 0 {
			return errors.New("usage: parley gates allow kubernetes --context <name>")
		}

		err = plugin.AllowContexts(names)
	default:
		return fmt.Errorf("parley gates: no command %q. Usage: %s", args[0], gatesUsage)
	}

	if err != nil {
		return err
	}

	_, states := plugin.ReadGates(plugin.EnvFromProcess())
	i := slices.IndexFunc(states, func(s plugin.CommandGateState) bool { return s.Name == strings.ToLower(args[1]) })
	s := states[i]
	fmt.Fprintf(w, "The %s gate is %s, from the next command of an agent.\n", s.Name, s.Word())
	if was := before[i].Contexts; args[0] != "allow" && len(was) > 0 {
		fmt.Fprintf(w, "Removed from the list of allowed contexts: %s\n", strings.Join(was, ", "))
	}

	if s.Source != plugin.GatesPath() {
		fmt.Fprintf(w, "note: %s decides here, because the stricter answer wins. To change it there, run this with no PARLEY_HOME, PARLEY_FEATURES or other HOME.\n", s.Source)
	}

	if s.Name == gate.KubernetesGate && s.State == plugin.GateOff {
		fmt.Fprintln(w, "kubectl and helm of an agent now use the context that is set on this machine, which can be production.")
		fmt.Fprintln(w, "To allow one cluster only: parley gates allow kubernetes --context <name>")
	}

	return nil
}

func printGates(w io.Writer, env plugin.Env) {
	_, states := plugin.ReadGates(env)
	for _, s := range states {
		fmt.Fprintf(w, "%-11s %s\n", s.Name, s.Word())
		fmt.Fprintf(w, "            %s\n            set by: %s\n", s.What, s.Source)
	}

	fmt.Fprintln(w, "\nA gate checks each shell command of an agent before it runs. Only a person changes one:")
	fmt.Fprintln(w, "  parley gates on <gate>\n  parley gates off <gate>\n  parley gates allow kubernetes --context <name>")
	fmt.Fprintln(w, "A gate is a guard against mistakes. It does not see what a script does.")
}

// oldGateSwitch is `parley enable|disable github-gate`.
func oldGateSwitch(w io.Writer, on bool) error {
	if err := cmdGates([]string{state(on), gate.GitHubGate}, w); err != nil {
		return err
	}

	fmt.Fprintf(w, "The command is now: parley gates %s %s\n", state(on), gate.GitHubGate)
	return nil
}

func currentGates() gate.Gates {
	gates, _ := plugin.ReadGates(plugin.EnvFromProcess())
	return gates
}
