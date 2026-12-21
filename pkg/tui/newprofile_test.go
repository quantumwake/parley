package tui

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

const enrollURL = "https://directory.example.com/enroll#en_secret"

// call is one command the TUI ran.
type call struct {
	line     string   // the command, without the profile every one is given
	args     []string // the same, whole
	env      []string
	terminal bool
}

// fakeRun notes each command and answers it: ok, unless failing has the
// words it starts with.
func fakeRun(calls *[]call, failing map[string]string) Runner {
	return func(id string, args, env []string, terminal bool) tea.Cmd {
		line := strings.TrimPrefix(strings.Join(args, " "), "--profile kind ")
		*calls = append(*calls, call{line, args, env, terminal})
		return func() tea.Msg {
			if why, ok := failing[line]; ok {
				return ranMsg{id: id, args: args, out: why, err: errors.New("exit status 4")}
			}

			return ranMsg{id: id, args: args, out: "said by " + line}
		}
	}
}

func fakeSetup() Setup {
	return Setup{
		Directory: "https://directory.statefs.io",
		CheckDirectory: func(s string) error {
			if !strings.HasPrefix(s, "https://") {
				return errors.New("that is not a URL")
			}
			return nil
		},
		CheckEnrollURL: func(s, _ string) error {
			if !strings.Contains(s, "#en_") {
				return errors.New("that is not an enrollment URL")
			}
			return nil
		},
		CheckAgentName: func(s string) error {
			if strings.Contains(s, " ") {
				return errors.New("that is not a name")
			}
			return nil
		},
		Name: func(_, auth string) string { return "new-" + auth },
		Have: func(string, string) string { return "" },
		Help: func(c string) string { return "  parley " + c + "  help of it\n      --use  --directory URL\n" },
	}
}

// emptyWorld is a machine where parley has nothing yet.
func emptyWorld(t *testing.T) plugin.Env {
	t.Helper()
	env := identitiesWorld(t)
	if err := os.RemoveAll(profile.Home()); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PARLEY_PROFILE", "")
	env = plugin.EnvFromProcess()
	env.Self = "/opt/parley"
	return env
}

// press sends keys, and the answers of the commands they start.
func press(t *testing.T, m model, keys ...string) model {
	t.Helper()
	for _, k := range keys {
		var msg tea.Msg = key(k)
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		case "tab":
			msg = tea.KeyMsg{Type: tea.KeyTab}
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case "ctrl+g":
			msg = tea.KeyMsg{Type: tea.KeyCtrlG}
		}

		for msg != nil {
			next, cmd := m.Update(msg)
			m, msg = next.(model), nil
			if cmd != nil && (m.pal != nil && m.pal.running != "" || m.wiz != nil && m.wiz.step == stepRunning || k == "u" || k == "p" || k == "y") {
				if r, ok := cmd().(ranMsg); ok {
					msg = r
				}
			}
		}
	}

	return m
}

func lines(calls []call) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.line)
	}

	return out
}

func TestAMachineWithNoProfileOpensWithTheQuestions(t *testing.T) {
	m := model{env: emptyWorld(t), setup: fakeSetup(), width: 110, height: 40}.opening()
	if m.wiz == nil || !m.wiz.first {
		t.Fatal("no questions on a machine with no profile")
	}

	for _, want := range []string{"WELCOME TO PARLEY", "statefs.io", "My organization's own statefs", "not available yet"} {
		if !strings.Contains(visible(m.View()), want) {
			t.Errorf("the welcome does not say %q:\n%s", want, visible(m.View()))
		}
	}

	// A profile that is there but not chosen: the list, and what to press.
	env := identitiesWorld(t)
	t.Setenv("PARLEY_PROFILE", "")
	m = model{env: plugin.EnvFromProcess(), setup: fakeSetup(), width: 110, height: 40}.opening()
	if m.wiz != nil || m.view != viewIdentities || !strings.Contains(visible(m.View()), "no profile is chosen here") {
		t.Errorf("profiles and no choice:\n%s", visible(m.View()))
	}

	// A profile in use: the usual first screen.
	if m = (model{env: env, setup: fakeSetup()}).opening(); m.wiz != nil || m.view != viewSeats {
		t.Errorf("a profile in use opened on %d", m.view)
	}
}

func TestTheFirstRunMakesAProfileAndSignsIn(t *testing.T) {
	for _, c := range []struct {
		name  string
		keys  []string
		calls []string
	}{
		{"a login at statefs.io", []string{"enter", "3", "enter", "3", "enter", "enter"}, []string{
			"scope on", "setup auto",
			"profile create new-oidc --directory https://directory.statefs.io --auth oidc",
			"--profile new-oidc login --no-guide", "profile use new-oidc", "--profile new-oidc whoami"}},
		{"statefs.ai is not taken; a key, projects only", []string{"3", "1", "4", enrollURL, "enter", "enter", "enter", "2", "enter"}, []string{
			"scope off", "setup auto",
			"profile create new-keypair --directory https://directory.statefs.io --auth keypair",
			"--profile new-keypair enroll", "profile use new-keypair --project", "--profile new-keypair whoami"}},
		{"my own statefs, later", []string{"2", "ftp", "enter", "esc", "2", "https://d.example.com/", "enter", "5", "enter", "3", "enter"}, []string{
			"scope off", "setup auto",
			"profile create new-oidc --directory https://d.example.com --auth oidc"}},
		{"every default: a login, then an agent that is tied to the person", []string{"enter", "enter", "enter", "enter", "enter", "enter"}, []string{
			"scope on", "setup auto",
			"profile create new-oidc --directory https://directory.statefs.io --auth oidc",
			"--profile new-oidc login --no-guide", "--profile new-oidc agent create my-agents --project", "--profile my-agents whoami"}},
		{"a login, then an agent that is there", []string{"1", "2", "enter", "3", "1", "enter"}, []string{
			"scope on", "setup auto",
			"profile create new-oidc --directory https://directory.statefs.io --auth oidc",
			"--profile new-oidc login --no-guide", "--profile new-oidc agent attach --as my-agents --default", "--profile my-agents whoami"}},
		{"a login, then an agent", []string{"1", "1", " x", "enter", "esc", "1", "enter", "2", "1", "enter"}, []string{
			"scope on", "setup auto",
			"profile create new-oidc --directory https://directory.statefs.io --auth oidc",
			"--profile new-oidc login --no-guide", "--profile new-oidc agent create my-agents --session", "--profile my-agents whoami"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			var calls []call
			m := model{env: emptyWorld(t), setup: fakeSetup(), width: 110, height: 40, run: fakeRun(&calls, nil)}.opening()
			last := len(c.keys) - 1
			m = press(t, m, c.keys[:last]...)
			review := visible(m.View())
			if len(calls) != 0 || !strings.Contains(review, "Nothing has changed yet") {
				t.Fatalf("before the last answer it ran %v:\n%s", lines(calls), review)
			}

			if strings.Contains(review, "en_secret") {
				t.Fatalf("the review shows the enrollment URL:\n%s", review)
			}

			m = press(t, m, c.keys[last])
			if got := lines(calls); !slices.Equal(got, c.calls) {
				t.Fatalf("ran:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(c.calls, "\n"))
			}

			for _, r := range calls {
				if strings.Contains(r.line, "secret") {
					t.Errorf("the enrollment URL is an argument: %s", r.line)
				}

				signIn := strings.HasSuffix(r.line, " login --no-guide") || strings.HasSuffix(r.line, " enroll") || strings.Contains(r.line, " agent ")
				if r.terminal != signIn {
					t.Errorf("%s: terminal %v", r.line, r.terminal)
				}

				if strings.HasSuffix(r.line, " enroll") && !slices.Equal(r.env, []string{"PARLEY_ENROLL_URL=" + enrollURL}) {
					t.Errorf("enroll got %v", r.env)
				}
			}

			if m.wiz.step != stepDone || !strings.Contains(visible(m.View()), "is ready") || m.wiz.enrollURL != "" {
				t.Fatalf("the end:\n%s", visible(m.View()))
			}

			// Enter opens the profile, and its end is this TUI's end.
			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			if m = next.(model); cmd == nil || m.wiz != nil {
				t.Fatal("enter did not open the profile")
			}

			if _, cmd = m.Update(profileExitMsg{name: "x"}); cmd == nil || cmd() != (tea.QuitMsg{}) {
				t.Error("the first run came back to an empty screen")
			}
		})
	}
}

// A step that fails says why; enter runs that step again, not the ones
// before it.
func TestAFailedStepIsTriedAgain(t *testing.T) {
	var calls []call
	failing := map[string]string{"--profile new-oidc login --no-guide": "the browser did not open"}
	m := model{env: identitiesWorld(t), setup: fakeSetup(), width: 110, height: 40, run: fakeRun(&calls, failing)}.newProfile(false)
	m = press(t, m, "1", "3", "enter", "4", "enter")
	if view := visible(m.View()); m.wiz.step != stepFailed || !strings.Contains(view, "the browser did not open") || !strings.Contains(view, "stopped while signing in") {
		t.Fatalf("after a failure:\n%s", view)
	}

	delete(failing, "--profile new-oidc login --no-guide")
	m = press(t, m, "enter")
	want := []string{"profile create new-oidc --directory https://directory.statefs.io --auth oidc",
		"--profile new-oidc login --no-guide", "--profile new-oidc login --no-guide", "--profile new-oidc whoami"}
	if got := lines(calls); m.wiz.step != stepDone || !slices.Equal(got, want) {
		t.Fatalf("ran %q", got)
	}
}

func TestANameThatIsTakenIsNotTaken(t *testing.T) {
	m := model{env: identitiesWorld(t), setup: fakeSetup(), width: 110, height: 40}.newProfile(false)
	m.setup.Name = func(string, string) string { return "kind" }
	m = press(t, m, "1", "3", "enter")
	if m.wiz.step != stepName || !strings.Contains(visible(m.View()), "kind is taken") {
		t.Fatalf("a taken name:\n%s", visible(m.View()))
	}

	if m = press(t, m, "esc", "esc", "esc"); m.wiz != nil {
		t.Fatal("esc did not leave the questions")
	}
}

// The keys of the PROFILES screen run the CLI's command for the profile
// under the cursor.
func TestProfileKeys(t *testing.T) {
	for _, c := range []struct {
		keys  []string
		calls []string
		says  string
	}{
		{[]string{"u"}, []string{"profile use sso"}, "said by profile use sso"},
		{[]string{"p"}, []string{"profile use sso --project"}, "said by"},
		{[]string{"l"}, []string{"--profile sso login --no-guide", "--profile sso whoami"}, "sso is ready"},
		{[]string{"x"}, nil, "put sso aside?"},
		{[]string{"x", "n"}, nil, "nothing changed"},
		{[]string{"x", "y"}, []string{"profile remove sso --yes"}, "said by"},
		{[]string{"k", "x", "y"}, nil, "kind is the one open here"},
	} {
		var calls []call
		env := identitiesWorld(t)
		m := model{env: env, view: viewIdentities, ids: identityRows(env, env), setup: fakeSetup(), width: 110, height: 40, run: fakeRun(&calls, nil)}
		m.cursor, _ = rowNamed(t, m.ids, "sso", "")
		m = press(t, m, c.keys...)
		if c.calls != nil && c.keys[0] == "x" && calls[0].args[1] != "kind" {
			t.Errorf("remove does not name the profile that is open: %q", calls[0].args)
		}

		if got := lines(calls); !slices.Equal(got, c.calls) || !strings.Contains(visible(m.View()), c.says) {
			t.Errorf("%v ran %q, want %q and %q:\n%s", c.keys, got, c.calls, c.says, visible(m.View()))
		}
	}
}

// A key profile asks for the URL only, then enrolls.
func TestSignInToAKeyProfile(t *testing.T) {
	var calls []call
	env := identitiesWorld(t)
	m := model{env: env, view: viewIdentities, ids: identityRows(env, env), setup: fakeSetup(), width: 110, height: 40, run: fakeRun(&calls, nil)}
	m = press(t, m, "l", enrollURL)
	if view := visible(m.View()); strings.Contains(view, "en_secret") || !strings.Contains(view, "SIGN IN TO kind") {
		t.Fatalf("the question:\n%s", view)
	}

	m = press(t, m, "enter")
	if got := lines(calls); !slices.Equal(got, []string{"enroll", "whoami"}) {
		t.Fatalf("ran %q", got)
	}
}

// A command that changes the machine's default does not move this TUI to
// another profile: its process has the first one's network fence.
func TestReloadKeepsTheProfile(t *testing.T) {
	env := identitiesWorld(t)
	m := model{env: env, acct: Account{Reload: func() plugin.Env {
		t.Setenv("PARLEY_PROFILE", "sso")
		return plugin.EnvFromProcess()
	}}}
	if got := m.reloaded().env.Profile.Label(); got != "kind" {
		t.Fatalf("the TUI moved to %s", got)
	}

	// With no profile yet, the first one chosen is the one it takes.
	m.env.Profile = plugin.Profile{Name: profile.Legacy}
	m.env.IdentityPath = ""
	if got := m.reloaded().env.Profile.Label(); got != "sso" {
		t.Fatalf("a TUI with no profile stayed with %s", got)
	}
}

// u on a machine where nothing was chosen: this TUI takes that profile.
func TestTheFirstProfileChosenIsTaken(t *testing.T) {
	env := identitiesWorld(t)
	ids := identityRows(env, env)
	env.Profile, env.IdentityPath = plugin.Profile{Name: profile.Legacy}, ""
	var calls []call
	m := model{env: env, view: viewIdentities, ids: ids, width: 110, height: 40, run: fakeRun(&calls, nil),
		acct: Account{Reload: func() plugin.Env {
			t.Setenv("PARLEY_PROFILE", "sso")
			return plugin.EnvFromProcess()
		}}}
	m.cursor, _ = rowNamed(t, m.ids, "sso", "")
	if m = press(t, m, "u"); m.env.Profile.Label() != "sso" {
		t.Fatalf("after u it acts as %s", m.env.Profile.Label())
	}
}

// The layout from before profiles has no directory of its own to compare an
// enrollment URL with.
func TestSignInToTheLegacyLayoutComparesWithNothing(t *testing.T) {
	compared := "not asked"
	m := model{env: identitiesWorld(t), setup: fakeSetup(), width: 110, height: 40}
	m.setup.CheckEnrollURL = func(_, directory string) error { compared = directory; return errors.New("no") }
	next, _ := m.signInTo(idRow{Profile: profile.Legacy, Auth: profile.AuthKeypair, Directory: "~/.statefs"})
	if m = press(t, next.(model), enrollURL, "enter"); compared != "" {
		t.Fatalf("compared with %q", compared)
	}
}

// What the questions refuse: an enrollment URL that the check refuses, and
// on a first run the d key, which the review does not offer.
func TestTheQuestionsCheckAndOfferOnlyWhatTheySay(t *testing.T) {
	m := model{env: identitiesWorld(t), setup: fakeSetup(), width: 110, height: 40}.newProfile(false)
	if m = press(t, m, "1", "4", "https://x.example.com/other", "enter"); m.wiz.step != stepURL || !strings.Contains(visible(m.View()), "not an enrollment URL") {
		t.Fatalf("a refused URL:\n%s", visible(m.View()))
	}

	// The home directory is no project, and Enter does not go past that.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	t.Chdir(home)
	terminal := plugin.ThisTerminal
	plugin.ThisTerminal = func() (string, bool) { return "", false }
	t.Cleanup(func() { plugin.ThisTerminal = terminal })
	m.wiz = &wizard{first: true, step: stepPlace, name: "n", signIn: signAgent, person: "me"}
	for _, key := range []string{"enter", "2"} {
		if m = press(t, m, key); m.wiz.step != stepPlace || !strings.Contains(m.wiz.note, "not possible here") {
			t.Errorf("%s at home, without a terminal:\n%s", key, visible(m.View()))
		}
	}

	if err := profile.UseDefault("sso"); err != nil {
		t.Fatal(err)
	}

	m = press(t, m, "3", "enter")
	if view := visible(m.View()); !strings.Contains(view, "for all agents on this machine, as the default. The default is sso now") {
		t.Errorf("the review does not name the old default:\n%s", view)
	}
}

func TestGalacticModeIsKept(t *testing.T) {
	env := identitiesWorld(t)
	m := model{env: env, view: viewIdentities, ids: identityRows(env, env), width: 110, height: 40}
	plain := visible(m.View())
	m = press(t, m, "ctrl+g")
	full := visible(m.View())
	if !galacticOn() || !strings.Contains(full, "PARLEY GALACTIC") || !strings.Contains(full, "chosen by") || !strings.Contains(full, "key file") && !strings.Contains(full, "network") {
		t.Fatalf("Galactic mode:\n%s", full)
	}

	if strings.Contains(plain, "chosen by") {
		t.Error("the plain screen shows the details")
	}

	if m = press(t, m, "ctrl+g"); m.galactic || galacticOn() {
		t.Error("ctrl+g did not switch it off again")
	}
}

// On a machine that has the person's profile, only the agent is new; a
// refusal leaves the questions where they can be tried again.
func TestAnAgentFromAProfileThatIsThere(t *testing.T) {
	var calls []call
	setup := fakeSetup()
	setup.Have = func(_, auth string) string { return map[string]string{profile.AuthOIDC: "me"}[auth] }
	m := model{env: identitiesWorld(t), setup: setup, width: 110, height: 40, run: fakeRun(&calls, map[string]string{"--profile me agent create my-agents": "you are not an admin"})}
	m = press(t, m.newProfile(false), "1")
	if view := visible(m.View()); !strings.Contains(view, "1-5 choose") {
		t.Errorf("the keys line does not count the answers:\n%s", view)
	}

	m = press(t, m, "1")
	if view := visible(m.View()); !strings.Contains(view, "You sign in with the profile me") {
		t.Fatalf("the name question:\n%s", view)
	}

	w := *m.wiz
	if err := m.checkText(w, "me"); err == nil || !strings.Contains(err.Error(), "you sign in with") {
		t.Errorf("the agent could take the person's profile: %v", err)
	}

	m = press(t, m, "enter", "4")
	if view := visible(m.View()); !strings.Contains(view, "not use it anywhere yet") || !strings.Contains(view, "make the agent my-agents") || strings.Contains(view, "make the profile") {
		t.Errorf("the review:\n%s", view)
	}

	m = press(t, m, "enter")
	if got := lines(calls); !slices.Equal(got, []string{"--profile me login --no-guide", "--profile me agent create my-agents"}) {
		t.Fatalf("ran %v", got)
	}

	if view := visible(m.View()); !strings.Contains(view, "It stopped while making the agent") || !strings.Contains(view, "you are not an admin") {
		t.Errorf("the refusal:\n%s", view)
	}

	if m = press(t, m, "esc"); !strings.Contains(m.flash, "the agent for my-agents is not ready; n") {
		t.Errorf("after esc: %q", m.flash)
	}

	// The person chose the agent for the machine, not their own account.
	m.wiz = &wizard{step: stepFailed, name: "my-agents", person: "me-2", signIn: signAgent, place: placeMachine}
	for _, a := range m.wiz.actions() {
		if a.args[0] == "profile" && (slices.Contains(a.args, "--use") || a.args[1] == "use") {
			t.Errorf("the person's own account is put to use: %q", a.args)
		}
	}
}

// An agent can have a terminal of its own. The questions are not for it.
func TestTheQuestionsAreNotForAnAgent(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	for _, m := range []model{model{env: emptyWorld(t), setup: fakeSetup(), width: 110, height: 40}.opening(), model{env: identitiesWorld(t), setup: fakeSetup(), width: 110, height: 40}.newProfile(false)} {
		if m.wiz != nil || !strings.Contains(visible(m.View()), "this is an agent session (claude-code)") {
			t.Errorf("it says:\n%s", visible(m.View()))
		}
	}
}
