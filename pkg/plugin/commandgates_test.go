package plugin

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gatesHome is a machine of its own: home is where HOME says, account is the
// home of the account.
func gatesHome(t *testing.T) (home, account string) {
	t.Helper()
	for _, v := range []string{"GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "ANTIGRAVITY_SOURCE_METADATA", "KAS_SESSION_ID",
		"CLAUDE_CODE_SESSION_ID", "CLAUDECODE", "PARLEY_FEATURES"} {
		t.Setenv(v, "")
		_ = os.Unsetenv(v)
	}

	home, account = t.TempDir(), t.TempDir()
	t.Setenv("PARLEY_HOME", filepath.Join(home, ".parley"))
	was := AccountHome
	AccountHome = func() string { return account }
	host := agentHost
	agentHost = hostFromEnv
	t.Cleanup(func() { AccountHome, agentHost = was, host })
	return home, account
}

func writeGates(t *testing.T, home, text string) {
	t.Helper()
	dir := filepath.Join(home, ".parley")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, GatesFile), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func gatesNow(env Env) string {
	g, states := ReadGates(env)
	words := []string{states[0].Word(), states[1].Word()}
	if (states[0].State == GateOff) != g.GitHubOff || (states[1].State == GateOff) != g.KubernetesOff || !slices.Equal(g.Contexts, states[1].Contexts) ||
		(states[1].State != GateContexts && len(g.Contexts) > 0) {
		words = append(words, "the list and the gate differ")
	}

	return strings.Join(words, " | ")
}

func TestTheStateOfTheGates(t *testing.T) {
	was := Env{Features: []string{GitHubGateFeature}}
	for _, c := range []struct {
		name, home, account, features string
		env                           Env
		want                          string
	}{
		{name: "nothing said", want: "off | on"},
		{name: "the switch of before", env: was, want: "on | on"},
		{name: "the new switch wins", env: was, home: `{"github":"off"}`, account: `{"kubernetes":"on"}`, want: "off | on"},
		{name: "off", home: `{"kubernetes":"off"}`, account: `{"kubernetes":"off"}`, want: "off | off"},
		{name: "HOME says off and the account nothing", home: `{"kubernetes":"off"}`, want: "off | on"},
		{name: "HOME says off and the account on", home: `{"github":"off","kubernetes":"off"}`, account: `{"github":"on","kubernetes":"on"}`, want: "on | on"},
		{name: "HOME says nothing and the account off", account: `{"kubernetes":"off"}`, want: "off | on"},
		{name: "HOME is stricter", home: `{"github":"on","kubernetes":"on"}`, account: `{"github":"off","kubernetes":"off"}`, want: "on | on"},
		{name: "contexts", home: `{"kubernetes":"contexts","contexts":["a","b"]}`, account: `{"kubernetes":"contexts","contexts":["b","c"]}`, want: "off | on, but for b"},
		{name: "no context in both", home: `{"kubernetes":"contexts","contexts":["a"]}`, account: `{"kubernetes":"contexts","contexts":["c"]}`, want: "off | on"},
		{name: "contexts and off", home: `{"kubernetes":"off"}`, account: `{"kubernetes":"contexts","contexts":["c"]}`, want: "off | on, but for c"},
		{name: "contexts under off", home: `{"kubernetes":"contexts","contexts":["a"]}`, account: `{"kubernetes":"off"}`, want: "off | on, but for a"},
		{name: "a list with another state", home: `{"kubernetes":"on","contexts":["a"]}`, account: `{"kubernetes":"off"}`, want: "off | on"},
		{name: "a variable turns it on", features: "ste, github-gate", want: "on | on"},
		{name: "a variable does not turn it off", env: was, features: "ste", want: "on | on"},
		{name: "a variable does not turn the new one off", home: `{"github":"on"}`, features: "ste", want: "on | on"},
		{name: "broken", home: `{`, account: `{"kubernetes":"off"}`, want: "on | on"},
		{name: "an unknown state", home: `{"kubernetes":"no"}`, account: `{"kubernetes":"off"}`, want: "on | on"},
		{name: "an unknown state of github", home: `{"github":"no","kubernetes":"off"}`, account: `{"kubernetes":"off"}`, want: "on | on"},
		{name: "broken in the account", home: `{"kubernetes":"off"}`, account: `[]`, want: "on | on"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home, account := gatesHome(t)
			if c.home != "" {
				writeGates(t, home, c.home)
			}

			if c.account != "" {
				writeGates(t, account, c.account)
			}

			if c.features != "" {
				t.Setenv("PARLEY_FEATURES", c.features)
			}

			if got := gatesNow(c.env); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}

			if g, _ := ReadGates(c.env); strings.Contains(c.name, "broken") != (g.Broken != "") && !strings.HasPrefix(c.name, "an unknown state") {
				t.Errorf("broken: %q", g.Broken)
			}
		})
	}
}

func TestAPersonChangesAGate(t *testing.T) {
	home, _ := gatesHome(t)
	AccountHome = func() string { return home } // as on a usual machine
	for _, c := range []struct {
		do   func() error
		want string
	}{
		{func() error { return SetGate("kubernetes", false) }, "off | off"},
		{func() error { return SetGate("github", true) }, "on | off"},
		{func() error { return AllowContexts([]string{"dev"}) }, "on | on, but for dev"},
		{func() error { return AllowContexts([]string{"b", "dev"}) }, "on | on, but for b, dev"},
		{func() error { return SetGate("kubernetes", true) }, "on | on"},
		{func() error { return AllowContexts([]string{"c"}) }, "on | on, but for c"},
		{func() error { return SetGate("github", false) }, "off | on, but for c"},
	} {
		if err := c.do(); err != nil {
			t.Fatal(err)
		}

		if got := gatesNow(Env{}); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}

	for _, err := range []error{SetGate("kube", false), AllowContexts(nil), AllowContexts([]string{"--server=x"}), AllowContexts([]string{"a b"}), AllowContexts([]string{""})} {
		if err == nil {
			t.Error("a wrong name is taken")
		}
	}

	if got := gatesNow(Env{}); got != "off | on, but for c" {
		t.Errorf("a refused change changed it: %q", got)
	}

	if info, err := os.Stat(GatesPath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", info, err)
	}
}

func TestAnAgentChangesNoGate(t *testing.T) {
	for _, v := range []string{"GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "KAS_SESSION_ID", "CLAUDE_CODE_SESSION_ID"} {
		t.Run(v, func(t *testing.T) {
			gatesHome(t)
			t.Setenv(v, "s")
			for _, err := range []error{SetGate("github", false), SetGate("kubernetes", false), SetGate("kubernetes", true), AllowContexts([]string{"x"})} {
				if !errors.Is(err, ErrGateIsForAPerson) {
					t.Errorf("it says %v", err)
				}
			}

			if _, err := os.Stat(GatesPath()); err == nil {
				t.Error("the file was written")
			}
		})
	}
}

// A file that a project commits cannot open a gate, in any place of it.
func TestAProjectOpensNoGate(t *testing.T) {
	gatesHome(t)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(dir, ProjectFeaturesFile)
	if err := os.WriteFile(file, []byte("github-gate off\nkubernetes off\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeGates(t, dir, `{"github":"off","kubernetes":"off"}`)
	t.Chdir(dir)
	if got := gatesNow(Env{Features: []string{GitHubGateFeature}}); got != "on | on" {
		t.Errorf("got %q", got)
	}

	rules, problems := ReadProjectFeatures(file)
	if len(rules) != 0 || len(problems) != 2 || !strings.Contains(problems[0], "parley gates") {
		t.Errorf("%v %q", rules, problems)
	}
}

// A list ends with its state: it does not come back later.
func TestAListOfContextsDoesNotComeBack(t *testing.T) {
	home, _ := gatesHome(t)
	AccountHome = func() string { return home }
	for _, on := range []bool{true, false} {
		if err := errors.Join(AllowContexts([]string{"old"}), SetGate("kubernetes", on)); err != nil {
			t.Fatal(err)
		}

		if b, err := os.ReadFile(GatesPath()); err != nil || strings.Contains(string(b), "old") {
			t.Errorf("on %v: the file keeps the list: %s %v", on, b, err)
		}
	}

	writeGates(t, home, `{"kubernetes":"off","contexts":["old"]}`)
	if err := AllowContexts([]string{"dev"}); err != nil {
		t.Fatal(err)
	}

	if got := gatesNow(Env{}); got != "off | on, but for dev" {
		t.Errorf("got %q", got)
	}
}
