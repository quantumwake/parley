package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"net/http"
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
	old, terminal := runningSessions, plugin.ThisTerminal
	runningSessions = func() []plugin.RunningSession { return nil }
	plugin.ThisTerminal = func() (string, bool) { return "tab-1", true }
	t.Cleanup(func() { runningSessions, plugin.ThisTerminal = old, terminal })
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
	has(t, said, "An agent of its own is safer", "Enter for shop-agent", "Where is this agent used?", "This project: "+shop+". It is used again next time (default)",
		"This terminal session only. It ends with the session", "All agents on this machine. It becomes the default", "make the agent shop-agent in acme",
		"The file is kept out of git commits", "Other projects and sessions do not change.", "The agent "+made+" is ready, and it is used in "+shop,
		"Restart the agent sessions that are open in this project.", "grant <channel> --user "+made, "parley --profile sso agent remove "+made)
	if strings.Contains(said, "An agent that I have") {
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
			plugin.ThisTerminal = func() (string, bool) { return "", false }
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

// parley does not judge who may make an agent. It asks the directory, and
// after its no the guide goes on with what is left. The place is not asked again.
func TestSeatGuideAfterTheDirectorysNo(t *testing.T) {
	no := func(w http.ResponseWriter) { writeCode(w, http.StatusForbidden, "", "tenant admin required") }
	for name, c := range map[string]struct {
		admin bool
		want  string
	}{
		"a member":         {false, "acme does not let members make agents yet. Ask an administrator, or choose another way:"},
		"an administrator": {true, "The directory made no agent: tenant admin required. Choose another way:"},
	} {
		t.Run(name, func(t *testing.T) {
			env, d, shop := inShop(t)
			d.orgs[0].IsAdmin, d.refuse = c.admin, no
			said, err := guide(t, seatGuide{env: env}, "1\nbot\n2\n1\n1\n1\n")
			if err != nil {
				t.Fatalf("%v\n%s", err, said)
			}

			before, after, asked := strings.Cut(said, c.want)
			if !asked || !strings.Contains(before, "1) A new agent") || strings.Contains(after, "A new agent") || strings.Contains(after, "Where is") {
				t.Errorf("it says:\n%s", said)
			}

			has(t, after, "1) My own account (default)", "2) Nobody now", "use the profile sso for the agents that you start in this terminal", "Go ahead?")
			if chosenIn(t, "tab-1", shop) != "sso" || !slices.Equal(profile.List(), []string{"sso"}) || len(d.seats) != 0 {
				t.Errorf("profiles %v, seats %v", profile.List(), d.seats)
			}
		})
	}

	env, d, shop := inShop(t)
	d.refuse = no
	said, err := guide(t, seatGuide{env: env}, "\n\n\n\n2\n")
	has(t, said, "parley setup")
	if _, serr := os.Stat(filepath.Join(shop, profile.ProjectFile)); err != nil || serr == nil {
		t.Errorf("nobody: %v, %v", err, serr)
	}

	_, err = guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot", place: agentPlace{project: true}}}, "-")
	if err == nil || !strings.Contains(err.Error(), "tenant admin required") || !strings.Contains(err.Error(), "Ask an administrator") {
		t.Errorf("with flags: %v", err)
	}
}

// An agent that is started later in the same terminal finds the choice. An
// agent in another terminal, or one with a choice of its own, does not.
func TestSeatGuideThisTerminal(t *testing.T) {
	env, d, shop := inShop(t)
	said, err := guide(t, seatGuide{env: env}, "1\nbot\n2\n1\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}

	has(t, said, "use it for the agents that you start in this terminal, until you close it", "end the agent when it is not used for 7 days", "used in this terminal session.\nStart your agents in this terminal.")
	if d.minted[0]["ephemeral_seconds"] != 604800.0 {
		t.Errorf("asked for %v", d.minted[0])
	}

	if err := profile.PinSession("s-own", "sso"); err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct{ session, terminal, want string }{
		"the same terminal": {"s-new", "tab-1", "bot"},
		"another terminal":  {"s-new", "tab-2", "sso"},
		"its own choice":    {"s-own", "tab-1", "sso"},
	} {
		sel, err := profile.Select(profile.Inputs{Session: c.session, Terminal: []string{"shell-in-shell", c.terminal, "app"}, CWD: shop})
		if err != nil || sel.Name != c.want {
			t.Errorf("%s: %s, %v", name, sel.Name, err)
		}
	}
}

func TestSeatGuideFlagsAnswer(t *testing.T) {
	env, d, shop := inShop(t)
	said, err := guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot", place: agentPlace{project: true}}}, "-")
	if err != nil || strings.Contains(said, "Go ahead?") || chosenIn(t, "", shop) != "bot" {
		t.Errorf("%v; the project acts as %s\n%s", err, chosenIn(t, "", shop), said)
	}

	// One flag: the other question and the yes are asked, or it is an error.
	said, err = guide(t, seatGuide{env: env, given: seatAnswers{agent: "red"}}, "2\n1\n")
	if err != nil || strings.Contains(said, "Who acts") || chosenIn(t, "tab-1", shop) != "red" {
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

// Both guides offer the machine, last, and name what was the default.
func TestSeatGuideForTheMachine(t *testing.T) {
	env, _, _ := inShop(t)
	said, err := guide(t, seatGuide{env: env, setup: true}, "1\nbot\n3\n1\n")
	if err != nil {
		t.Fatal(err)
	}

	has(t, said, "use it for all agents on this machine, as the default. The default is sso now", "A project or a session with its own choice keeps it.", "used for all agents on this machine")
	if strings.Contains(said, "do not change") || strings.Contains(said, "Restart") || chosenIn(t, "", t.TempDir()) != "bot" {
		t.Errorf("the machine acts as %s\n%s", chosenIn(t, "", t.TempDir()), said)
	}

	if err := profile.UseDefault("sso"); err != nil { // what inProject checks
		t.Fatal(err)
	}

	if _, err := guide(t, seatGuide{env: env, given: seatAnswers{own: true, place: agentPlace{use: true}}}, "-"); err != nil {
		t.Errorf("--default: %v", err)
	}
}

func TestSessionFlag(t *testing.T) {
	for typed, want := range map[string]agentPlace{
		"--session":                           {session: true},
		"--session --own-account":             {session: true},
		"--session s-1":                       {session: true, sessionID: "s-1"},
		"--session=s-1 --agent bot":           {session: true, sessionID: "s-1"},
		"--agent bot --session s-1 --default": {session: true, sessionID: "s-1", use: true},
		"--default":                           {use: true},
	} {
		var a seatAnswers
		fs := flag.NewFlagSet("login", flag.ContinueOnError)
		a.flags(fs)
		if err := fs.Parse(joinSession(strings.Fields(typed))); err != nil || a.place != want || fs.NArg() != 0 {
			t.Errorf("%s: %+v, %v", typed, a.place, err)
		}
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

	has(t, said, "One project: I type its directory. It is used again next time (default)", "there is no such directory", "Enter for my-agent")
}

func TestLoginFlags(t *testing.T) {
	inShop(t)
	for want, args := range map[string][]string{
		"--no-guide goes with none of": {"--no-guide", "--project"},
		"one of --agent":               {"--agent", "a", "--own-account"},
		"one of --project":             {"--project", "--session", "s-1"},
		"--session and --default":      {"--default", "--session"},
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

// A new agent does not see the channels of the one before it. The person
// learns that before the yes, and only when it is so.
func TestSeatGuideSaysWhatGoesOutOfSight(t *testing.T) {
	env, d, _ := inShop(t)
	if said, err := create(t, env, "old"); err != nil {
		t.Fatalf("%v\n%s", err, said)
	}

	old := d.seats[0]["username"].(string)
	const lost = " now. The new agent does not see its channels until you give them."
	for name, c := range map[string]struct {
		pin   agentPlace // where the old agent is used
		given seatAnswers
		want  string
	}{
		"the default is the person": {agentPlace{}, seatAnswers{agent: "bot", place: agentPlace{project: true}}, "This project uses your own account" + lost},
		"the project has an agent":  {agentPlace{project: true}, seatAnswers{agent: "bot", place: agentPlace{project: true}}, "This project uses " + old + lost},
		"so has this terminal":      {agentPlace{session: true, sessionID: "tab-1"}, seatAnswers{agent: "bot", place: agentPlace{session: true}}, "This terminal session uses " + old + lost},
		"so has that session":       {agentPlace{session: true, sessionID: "s-9"}, seatAnswers{agent: "bot", place: agentPlace{session: true, sessionID: "s-9"}}, "That session uses " + old + lost},
		"the machine":               {agentPlace{project: true}, seatAnswers{agent: "bot", place: agentPlace{use: true}}, "The agents on this machine use your own account" + lost},
		"an agent that is there":    {agentPlace{}, seatAnswers{agent: "old", place: agentPlace{project: true}}, old + " does not see its channels, except the ones that it has access to already."},
		"the same agent again":      {agentPlace{project: true}, seatAnswers{agent: "old", place: agentPlace{project: true}}, ""},
		"their own account":         {agentPlace{project: true}, seatAnswers{own: true, place: agentPlace{project: true}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			_ = os.Remove(profile.SessionPinPath("tab-1"))
			c.pin.dir = profile.PinDir(dir)
			if err := c.pin.put("old"); err != nil {
				t.Fatal(err)
			}

			if err := c.given.check("login"); err != nil {
				t.Fatal(err)
			}

			plan, _, err := seatGuide{env: env, given: c.given}.ask(context.Background())
			if err != nil {
				t.Fatal(err)
			}

			if got := plan.leaves(env); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
				t.Errorf("it says %q, want %q", got, c.want)
			}
		})
	}

	said, err := guide(t, seatGuide{env: env}, "1\nbot\n1\n2\n")
	if at := strings.Index(said, "uses your own account"+lost); err != nil || at < 0 || at > strings.Index(said, "Go ahead?") {
		t.Errorf("before the yes: %v\n%s", err, said)
	}
}
