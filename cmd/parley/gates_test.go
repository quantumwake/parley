package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/gatecli"
	"github.com/quantumwake/parley/pkg/plugin"
)

func gatesMachine(t *testing.T) string {
	t.Helper()
	for _, v := range []string{"GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "ANTIGRAVITY_SOURCE_METADATA", "KAS_SESSION_ID",
		"CLAUDE_CODE_SESSION_ID", "CLAUDECODE", "PARLEY_FEATURES"} {
		t.Setenv(v, "")
		_ = os.Unsetenv(v)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PARLEY_HOME", filepath.Join(home, ".parley"))
	was := plugin.AccountHome
	plugin.AccountHome = func() string { return home }
	t.Cleanup(func() { plugin.AccountHome = was })
	return home
}

// hookSays runs the hook of an agent on one command, as this parley would now.
func hookSays(t *testing.T, line string) (int, string) {
	t.Helper()
	var out, errs bytes.Buffer
	io := gatecli.IO{Stdin: strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"` + line + `"}}`), Stdout: &out, Stderr: &errs,
		Now: time.Now, Getwd: os.Getwd, Session: func() string { return "s" }, Derived: func() string { return "" },
		Deps:  func(string) gate.Deps { return gate.Deps{Repos: gate.FakeRepos{}} },
		Gates: realGateIO().Gates}
	return gatecli.Main([]string{"check", "--hook", "claude"}, io), errs.String()
}

// Each change counts at the next command, with nothing restarted.
func TestGatesFromTheCommandToTheHook(t *testing.T) {
	gatesMachine(t)
	for _, c := range []struct {
		args          []string
		says          string
		kube, dev, gh int
	}{
		{nil, "set by: default", 2, 2, 0},
		{[]string{"off", "kubernetes"}, "can be production", 0, 0, 0},
		{[]string{"allow", "kubernetes", "--context", "dev"}, "on, but for dev", 2, 0, 0},
		{[]string{"on", "github"}, "The github gate is on", 2, 0, 2},
		{[]string{"on", "Kubernetes"}, "Removed from the list of allowed contexts: dev", 2, 2, 2},
		{[]string{"off", "github"}, "The github gate is off", 2, 2, 0},
	} {
		var out bytes.Buffer
		if err := cmdGates(c.args, &out); err != nil || !strings.Contains(out.String(), c.says) {
			t.Fatalf("%v: %v\n%s", c.args, err, out.String())
		}

		for line, want := range map[string]int{"kubectl get pods": c.kube, "kubectl --context dev get pods": c.dev, "git push origin main": c.gh} {
			if got, why := hookSays(t, line); got != want {
				t.Errorf("after %v, %s: %d, want %d: %s", c.args, line, got, want, why)
			}
		}
	}

	for _, args := range [][]string{{"on"}, {"off", "kube"}, {"off", "github", "kubernetes"}, {"allow", "github", "--context", "x"}, {"allow", "kubernetes"},
		{"allow", "kubernetes", "dev"}, {"allow", "kubernetes", "--context", "--x"}, {"what"}} {
		if err := cmdGates(args, &bytes.Buffer{}); err == nil {
			t.Errorf("parley gates %v is taken", args)
		}
	}
}

func TestTheOldSwitchOfTheGitHubGate(t *testing.T) {
	gatesMachine(t)
	for _, on := range []bool{true, false} {
		out := stdoutOf(t, func() error { return cmdEnableFeature([]string{"github-gate"}, on) })
		if !strings.Contains(out, "parley gates "+state(on)+" github") {
			t.Errorf("it does not say the new command:\n%s", out)
		}

		if got, _ := hookSays(t, "git push origin main"); (got == 2) != on {
			t.Errorf("on %v: the hook says %d", on, got)
		}
	}

	if err := cmdEnableFeature([]string{"github-gate", "--project"}, false); err == nil {
		t.Error("a project changes a gate")
	}
}

func TestAnAgentSessionChangesNoGate(t *testing.T) {
	home := gatesMachine(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s")
	for _, args := range [][]string{{"off", "kubernetes"}, {"on", "github"}, {"allow", "kubernetes", "--context", "x"}} {
		if err := cmdGates(args, &bytes.Buffer{}); !errors.Is(err, plugin.ErrGateIsForAPerson) {
			t.Errorf("parley gates %v: %v", args, err)
		}
	}

	if err := cmdEnableFeature([]string{"github-gate"}, false); !errors.Is(err, plugin.ErrGateIsForAPerson) {
		t.Errorf("the old switch: %v", err)
	}

	if err := cmdGates(nil, &bytes.Buffer{}); err != nil {
		t.Errorf("an agent may look: %v", err)
	}

	if _, err := os.Stat(filepath.Join(home, ".parley", plugin.GatesFile)); err == nil {
		t.Error("the file was written")
	}
}

func TestSettingsGatesIsParleyGates(t *testing.T) {
	for in, want := range map[string]string{
		"settings gates":                       "gates",
		"settings gates off github":            "gates off github",
		"settings gates --gate x":              "config --gate x", // the word that the delivery gates had
		"settings directory --directory https": "config --directory https",
	} {
		if got := strings.Join(groupArgs(strings.Fields(in)), " "); got != want {
			t.Errorf("parley %s is parley %s, want %s", in, got, want)
		}
	}
}

// A hook call that parley cannot read is refused, but not with each gate off.
func TestAnUnreadableCallWithEachGateOff(t *testing.T) {
	for _, off := range []bool{false, true} {
		var out, errs bytes.Buffer
		io := gatecli.IO{Stdin: strings.NewReader("{"), Stdout: &out, Stderr: &errs, Now: time.Now, Getwd: os.Getwd,
			Session: func() string { return "s" }, Derived: func() string { return "" },
			Gates: func() gate.Gates { return gate.Gates{GitHubOff: off, KubernetesOff: off} }}
		if got := gatecli.Main([]string{"check", "--hook", "claude"}, io); (got == 0) != off {
			t.Errorf("each gate off %v: exit %d, %s", off, got, errs.String())
		}
	}
}
