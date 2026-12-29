package gate

import (
	"strings"
	"testing"
)

// Each line of the list runs while the gates are on, and nothing near it does.
func TestTheLinesThatSetUpAShell(t *testing.T) {
	states := []Gates{{}, {GitHubOff: true}, {KubernetesOff: true}, {GitHubOff: true, Contexts: []string{"dev"}}}
	if len(setupCommands) != 35 {
		t.Errorf("%d commands on the list: is the new one safe?", len(setupCommands))
	}

	for c := range setupCommands {
		words := strings.Fields(c)
		if printers[words[0]] || shells[words[0]] || words[0] == "echo" || words[0] == "printf" {
			t.Errorf("%s prints any text", c)
		}

		for _, g := range states {
			for _, line := range []string{`eval "$(` + c + `)"`, "eval $(" + c + ")", `eval "$( ` + c + ` )"; ls`, `export PATH=/x:$PATH; eval "$(` + c + `)"`} {
				if r := gated1(g, line); !r.Allow && !(g.Contexts == nil && !g.GitHubOff && strings.HasPrefix(line, "export")) {
					t.Errorf("%+v: %s: %s", g, line, r.Reason)
				}
			}

			less := strings.Join(words[:len(words)-1], " ")
			near := []string{
				`eval "$(` + c + ` x)"`, `eval "$(x ` + c + `)"`, `eval "$(./` + c + `)"`, `eval "$(` + c + `; echo x)"`, `eval "$(` + c + ` | cat)"`,
				`eval "$(` + c + ` && echo x)"`, `eval "$(` + c + ` $X)"`, `eval "$(A=1 ` + c + `)"`, "eval \"$(" + c + "\necho x)\"",
				`eval "$(` + c + `) x"`, `eval "x $(` + c + `)"`, `eval "$(` + c + `)" x`, `eval x "$(` + c + `)"`, `eval "$(` + c + `)$X"`, `eval "$X$(` + c + `)"`,
				`eval "$(` + c + `)$(` + c + `)"`, `eval "$(eval "$(` + c + `)")"`, words[0] + `() { echo x; }; eval "$(` + c + `)"`,
				"alias " + words[0] + "='echo x'; eval \"$(" + c + ")\"", "function " + words[0] + " { echo x; }; eval \"$(" + c + ")\"",
			}
			if less != "" && !setupCommands[less] {
				near = append(near, `eval "$(`+less+`)"`)
			}

			for _, line := range near {
				if r := gated1(g, line); r.Allow {
					t.Errorf("%+v: it runs: %q", g, line)
				}
			}
		}

		// It can move the kubeconfig.
		if r := gated1(states[3], `eval "$(`+c+`)"; kubectl --context dev get pods`); r.Allow {
			t.Errorf("a cluster command after %s runs", c)
		}
	}

	for _, c := range []string{"echo x", "printf x", "cat f", "bash -c x", "python3 -c x", "starship init fish", "direnv export bash", "mise activate zsh", "brew", "brew list"} {
		r := gated1(Gates{GitHubOff: true}, `eval "$(`+c+`)"`)
		if r.Allow || !strings.Contains(r.Reason, "parley gates off kubernetes") {
			t.Errorf("%s: %+v", c, r)
		}
	}
}
