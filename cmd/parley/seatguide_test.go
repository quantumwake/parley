package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// inShop is inProject in a git repository with the name shop.
func inShop(t *testing.T) (plugin.Env, *agentDirectory, string) {
	t.Helper()
	env, d, dir := inProject(t)
	old := runningSessions
	runningSessions = func() []plugin.RunningSession { return nil }
	t.Cleanup(func() { runningSessions = old })
	shop := filepath.Join(dir, "shop")
	if err := os.MkdirAll(filepath.Join(shop, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(shop)
	return env, d, shop
}

// guide runs the questions. typed "-" is nobody to ask.
func guide(t *testing.T, g seatGuide, typed string) (said string, err error) {
	t.Helper()
	plugin.SetProfileFlag("sso")
	var out bytes.Buffer
	g.out = &out
	if typed != "-" {
		g.p = &prompt{in: answers(typed).in, out: &out}
	}

	said = captureStdout(t, func() { err = g.run(context.Background()) })
	return out.String() + said, err
}

func has(t *testing.T, said string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(said, w) {
			t.Errorf("it does not say %q:\n%s", w, said)
		}
	}
}

func excluded(dir string) bool {
	b, _ := os.ReadFile(filepath.Join(dir, ".git", "info", "exclude"))
	return strings.Contains(string(b), profile.ProjectFile+"\n")
}

// Enter on every question: a new agent, named after the project, for it only.
func TestSeatGuideEveryDefault(t *testing.T) {
	env, d, shop := inShop(t)
	d.keys = nil
	sub := filepath.Join(shop, "cmd")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(sub)
	said, err := guide(t, seatGuide{env: env}, "\n\n\n\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}

	made := d.seats[0]["username"].(string)
	has(t, said, "An agent of its own is safer", "Enter for shop-agent", "This project: "+shop+" (default)", "make the agent shop-agent in acme",
		"The file is kept out of git commits", "Other projects and sessions do not change.", "The agent "+made+" is ready, and it is used in "+shop,
		"Restart the agent sessions that are open in this project.", "grant <channel> --user "+made, "parley --profile sso agent remove "+made)
	if strings.Contains(said, "All sessions") || strings.Contains(said, "An agent that I have") {
		t.Errorf("a choice that is not there:\n%s", said)
	}

	if _, ends := d.minted[0]["ephemeral_seconds"]; ends || chosenIn(t, "any", sub) != "shop-agent" || !excluded(shop) {
		t.Errorf("asked for %v; the project acts as %s; excluded %v", d.minted[0], chosenIn(t, "any", sub), excluded(shop))
	}

	// Signing in again there asks nothing.
	said, err = guide(t, seatGuide{env: env}, "-")
	if err != nil || strings.TrimSpace(said) != "This project uses the agent "+made+". To change it: parley login --agent <name> --project" {
		t.Errorf("again: %v\n%s", err, said)
	}
}

func TestSeatGuideOneSession(t *testing.T) {
	running := []plugin.RunningSession{
		{ID: "s-1", Program: "Claude Code", Dir: "/work/shop", Handle: "champion", At: time.Now()},
		{ID: "s-2", Program: "Grok", Dir: "/work/shop", At: time.Now().Add(-12 * time.Minute)},
	}
	for name, c := range map[string]struct {
		running []plugin.RunningSession
		typed   string
		session string
	}{
		"from the list":           {running, "1\nbot\n2\n2\n1\n", "s-2"},
		"another one":             {running, "1\nbot\n2\n3\n../x\ns-7\n1\n", "s-7"},
		"no session can be shown": {nil, "1\nbot\n2\ns-7\n1\n", "s-7"},
	} {
		t.Run(name, func(t *testing.T) {
			env, d, shop := inShop(t)
			runningSessions = func() []plugin.RunningSession { return c.running }
			said, err := guide(t, seatGuide{env: env}, c.typed)
			if err != nil {
				t.Fatalf("%v\n%s", err, said)
			}

			has(t, said, "end the agent when that session does not use it for 7 days", "used in the session "+c.session)
			if c.running != nil {
				has(t, said, "active now", "12 minutes ago", "champion")
			}

			if d.minted[0]["ephemeral_seconds"] != 604800.0 || chosenIn(t, c.session, shop) != "bot" || chosenIn(t, "other", shop) != "sso" {
				t.Errorf("asked for %v", d.minted[0])
			}

			plugin.SetProfileFlag("bot")
			if !plugin.SessionSeatEnded(plugin.EnvFromProcess(), errors.New("token exchange: HTTP 401")) {
				t.Error("the profile is not marked as a session's")
			}
		})
	}
}

func TestSeatGuideAnAgentThatIHave(t *testing.T) {
	env, d, shop := inShop(t)
	d.keys = []map[string]any{key("key-1", "read")}
	d.seats = []map[string]any{seat("bot-1", "agent", "acct-ana-1", "inv-9"), seat("bens-bot", "agent", "acct-ben", "inv-8")}
	said, err := guide(t, seatGuide{env: env}, "2\n1\n1\n1\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}

	has(t, said, "bot-1, made 2026-12-19", "make a key of the agent bot-1 on this machine", "The agent bot-1 is ready")
	if strings.Contains(said, "bens-bot") || len(d.minted) != 0 || chosenIn(t, "", shop) != "bot-1" {
		t.Errorf("minted %v, the project acts as %s\n%s", d.minted, chosenIn(t, "", shop), said)
	}

	// Its key is here now: no other key is made for the session.
	said, err = guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot-1", place: agentPlace{sessionID: "s-1"}}}, "-")
	if err != nil || len(d.keyFor) != 1 || chosenIn(t, "s-1", shop) != "bot-1" || strings.Contains(said, "make a key") {
		t.Errorf("%v, %d keys\n%s", err, len(d.keyFor), said)
	}
}

func TestSeatGuideMyOwnAccount(t *testing.T) {
	env, d, shop := inShop(t)
	said, err := guide(t, seatGuide{env: env}, "2\n1\n1\n")
	b, _ := os.ReadFile(filepath.Join(shop, profile.ProjectFile))
	if err != nil || len(d.minted) != 0 || strings.TrimSpace(string(b)) != "sso" {
		t.Errorf("%v, minted %v, pin %q\n%s", err, d.minted, b, said)
	}

	if said, _ = guide(t, seatGuide{env: env}, "-"); !strings.Contains(said, "This project uses your own account (profile sso)") {
		t.Errorf("again:\n%s", said)
	}
}

// Before the yes nothing changes, here or at the directory.
func TestSeatGuideNothingBeforeTheYes(t *testing.T) {
	for name, typed := range map[string]string{
		"no answer":           "",
		"gone at the name":    "1\n",
		"gone at the place":   "1\nbot\n",
		"gone before the yes": "1\nbot\n1\n",
		"no":                  "1\nbot\n1\n2\n",
	} {
		t.Run(name, func(t *testing.T) {
			env, d, shop := inShop(t)
			said, err := guide(t, seatGuide{env: env}, typed)
			has(t, said, "You are signed in. No agent was made, and nothing else changed.")
			if _, serr := os.Stat(filepath.Join(shop, profile.ProjectFile)); err != nil || serr == nil || len(d.minted) != 0 || excluded(shop) || !slices.Equal(profile.List(), []string{"sso"}) {
				t.Errorf("%v; minted %v; profiles %v", err, d.minted, profile.List())
			}
		})
	}
}

func TestSeatGuideWhoCannotMakeAnAgent(t *testing.T) {
	env, d, _ := inShop(t)
	d.orgs[0].IsAdmin = false
	d.seats = []map[string]any{seat("bot-1", "agent", "acct-ana-1", "inv-9")}
	said, err := guide(t, seatGuide{env: env}, "3\n")
	if err != nil {
		t.Fatal(err)
	}

	has(t, said, "You are not an admin of acme, so you cannot make an agent there.", "1) An agent that I have (default)", "2) My own account", "3) Nobody now", "parley setup")
	if strings.Contains(said, "A new agent") {
		t.Errorf("a new agent is offered:\n%s", said)
	}

	_, err = guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot", place: agentPlace{project: true}}}, "-")
	if err == nil || !strings.Contains(err.Error(), "not an admin") || len(d.minted) != 0 {
		t.Errorf("with a flag: %v", err)
	}
}

func TestSeatGuideFlagsAnswer(t *testing.T) {
	env, d, shop := inShop(t)
	said, err := guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot", place: agentPlace{project: true}}}, "-")
	if err != nil || strings.Contains(said, "Go ahead?") || chosenIn(t, "", shop) != "bot" {
		t.Errorf("%v; the project acts as %s\n%s", err, chosenIn(t, "", shop), said)
	}

	// One flag: the other question and the yes are asked, or it is an error.
	said, err = guide(t, seatGuide{env: env, given: seatAnswers{agent: "red"}}, "2\ns-1\n1\n")
	if err != nil || strings.Contains(said, "Who acts") || chosenIn(t, "s-1", shop) != "red" {
		t.Errorf("%v\n%s", err, said)
	}

	for name, given := range map[string]seatAnswers{
		"where is not said":  {agent: "blue"},
		"who is not said":    {place: agentPlace{project: true}},
		"two answers to who": {agent: "blue", own: true, place: agentPlace{project: true}},
		"two places":         {agent: "blue", place: agentPlace{project: true, sessionID: "s-1"}},
		"a bad name":         {agent: "Blue Bot", place: agentPlace{project: true}},
	} {
		if _, err := guide(t, seatGuide{env: env, given: given}, "-"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}

	if len(d.minted) != 2 {
		t.Errorf("%d agents were made", len(d.minted))
	}
}

func TestSeatGuideSaysWhenAStepFails(t *testing.T) {
	env, d, shop := inShop(t)
	d.revokedKeys = true
	said, err := guide(t, seatGuide{env: env}, "\n\n\n\n")
	if err == nil || !strings.Contains(err.Error(), "parley could not make the agent") || !strings.Contains(err.Error(), "You can run the command again") ||
		strings.Contains(said, "is ready") || chosenIn(t, "", shop) != "sso" {
		t.Errorf("%v\n%s", err, said)
	}
}

func TestSeatGuideMakesTheOrganizationFirst(t *testing.T) {
	env, d, shop := inShop(t)
	d.orgs = nil
	f, _, err := profile.Load("sso")
	if err != nil {
		t.Fatal(err)
	}

	f.Tenant = ""
	if err := profile.Save(f); err != nil {
		t.Fatal(err)
	}

	env = reread(env)
	if said, err := guide(t, seatGuide{env: env}, "1\nTeam\nbot\n1\n2\n"); err != nil || len(d.orgs) != 0 {
		t.Errorf("after a no: %v, %v\n%s", err, d.orgs, said)
	}

	if _, err := guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot", place: agentPlace{project: true}}}, "-"); err == nil || !strings.Contains(err.Error(), "org create") {
		t.Errorf("with nobody to ask: %v", err)
	}

	said, err := guide(t, seatGuide{env: env}, "1\nTeam\nbot\n1\n1\n")
	if err != nil || len(d.orgs) != 1 || chosenIn(t, "", shop) != "bot" {
		t.Errorf("%v, %v\n%s", err, d.orgs, said)
	}

	has(t, said, "make the organization Team, with you as its admin", "make the agent bot in Team")
}

// Only `parley setup` offers the machine, and never as the answer for Enter.
func TestSeatGuideForTheMachine(t *testing.T) {
	env, _, _ := inShop(t)
	said, err := guide(t, seatGuide{env: env, machine: true}, "1\nbot\n3\n1\n")
	if err != nil {
		t.Fatal(err)
	}

	has(t, said, "3) All sessions on this machine", "used for all sessions on this machine")
	if strings.Contains(said, "do not change") || chosenIn(t, "", t.TempDir()) != "bot" {
		t.Errorf("the machine acts as %s\n%s", chosenIn(t, "", t.TempDir()), said)
	}

	if err := profile.UseDefault("sso"); err != nil { // what inProject checks
		t.Fatal(err)
	}
}

// The home directory is no project, so the guide asks for one.
func TestSeatGuideInTheHomeDirectory(t *testing.T) {
	env, _, shop := inShop(t)
	home := filepath.Dir(shop)
	t.Setenv("HOME", home)
	t.Chdir(home)
	said, err := guide(t, seatGuide{env: env}, "1\n\n1\n~/nowhere\n~/shop\n1\n")
	if err != nil || chosenIn(t, "", shop) != "my-agent" || chosenIn(t, "", home) != "sso" {
		t.Errorf("%v; %s acts as %s\n%s", err, shop, chosenIn(t, "", shop), said)
	}

	has(t, said, "One project: I type its directory (default)", "there is no such directory", "Enter for my-agent")
}

func TestLoginFlags(t *testing.T) {
	inShop(t)
	for want, args := range map[string][]string{
		"--no-guide goes with none of": {"--no-guide", "--project"},
		"one of --agent":               {"--agent", "a", "--own-account"},
		"one of --project":             {"--project", "--session", "s-1"},
		"not a session id":             {"--session", "../x"},
	} {
		if err := cmdLogin(context.Background(), args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v", args, err)
		}
	}

	t.Setenv("CLAUDECODE", "1")
	if err := cmdLogin(context.Background(), []string{"--agent", "bot", "--project"}); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("in an agent session: %v", err)
	}
}

// Where an agent acts, `parley login` is for the person who made it.
func TestLoginIsForThePerson(t *testing.T) {
	env, _, shop := inShop(t)
	if _, err := guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot", place: agentPlace{project: true}}}, "-"); err != nil {
		t.Fatal(err)
	}

	made := []string{}
	old := makePerson
	t.Cleanup(func() { makePerson = old })
	makePerson = func(args []string) error {
		made = append(made, strings.Join(args, " "))
		return profile.Create(profile.File{Version: profile.Version, Name: args[0], Directory: args[2], Network: profile.Network{Scope: "any"},
			Auth: profile.Auth{Kind: profile.AuthOIDC, Issuer: "https://id.example.com", ClientID: "parley"}})
	}
	person := func(p *prompt) (string, error) {
		plugin.SetProfileFlag("")
		got, err := personHere(context.Background(), plugin.EnvFromProcess(), p)
		return got.Profile.Name, err
	}

	if name, err := person(nil); name != "sso" || err != nil {
		t.Errorf("in %s: %s, %v", shop, name, err)
	}

	plugin.SetProfileFlag("bot") // named: the login says that it has none
	if got, err := personHere(context.Background(), plugin.EnvFromProcess(), nil); got.Profile.Name != "bot" || err != nil {
		t.Errorf("a profile that the person named: %s, %v", got.Profile.Name, err)
	}

	// Two of them: the one in the agent's organization, else a question.
	f, _, _ := profile.Load("sso")
	f.Name, f.Tenant = "sso2", "other"
	if err := profile.Create(f); err != nil {
		t.Fatal(err)
	}

	if name, err := person(nil); name != "sso" || err != nil {
		t.Errorf("two organizations: %s, %v", name, err)
	}

	f.Tenant = "acme"
	if err := profile.Save(f); err != nil {
		t.Fatal(err)
	}

	if _, err := person(nil); err == nil || !strings.Contains(err.Error(), "sso, sso2") {
		t.Errorf("nobody to ask: %v", err)
	}

	if name, err := person(answers("2\n")); name != "sso2" || err != nil || len(made) != 0 {
		t.Errorf("the second: %s, %v, made %v", name, err, made)
	}
}

func TestLoginOnANewMachine(t *testing.T) {
	isolatedProfiles(t)
	t.Cleanup(func() { plugin.SetProfileFlag("") })
	old := makePerson
	t.Cleanup(func() { makePerson = old })
	makePerson = func(args []string) error {
		if got := strings.Join(args, " "); got != "statefs-io --directory "+defaultDirectory+" --auth oidc" {
			t.Errorf("made %s", got)
		}

		return profile.Create(profile.File{Version: profile.Version, Name: args[0], Directory: args[2], Network: profile.Network{Scope: "any"},
			Auth: profile.Auth{Kind: profile.AuthOIDC, Issuer: "https://id.example.com", ClientID: "parley"}})
	}
	got, err := personHere(context.Background(), plugin.EnvFromProcess(), nil)
	if err != nil || got.Profile.Name != "statefs-io" {
		t.Fatalf("%s, %v", got.Profile.Name, err)
	}

	if _, err := os.Stat(profile.DefaultPinPath()); err == nil {
		t.Error("it is the machine's default")
	}
}

func TestSessionLinesAreColumns(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	now := time.Now()
	lines := sessionLines([]plugin.RunningSession{
		{Program: "Claude Code", Dir: filepath.Join(home, "shop"), Handle: "cove", At: now},
		{Program: "Grok", Dir: "/w", At: now.Add(-3 * time.Hour)},
		{Program: "Grok", At: now.Add(-73 * time.Hour)},
	}, now)
	want := []string{"Claude Code  ~/shop  cove  active now", "Grok         /w            3 hours ago", "Grok                       3 days ago"}
	if !slices.Equal(lines, want) {
		t.Errorf("got\n%s", strings.Join(lines, "\n"))
	}
}
