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

// Enter on every question, and 1 for the place: a new agent, named after the
// project, for it only. For an agent, Enter on the place is this session.
func TestSeatGuideEveryDefault(t *testing.T) {
	env, d, shop := inShop(t)
	d.keys = nil
	sub := filepath.Join(shop, "cmd")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(sub)
	said, err := guide(t, seatGuide{env: env}, "\n\n1\n\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}

	made := d.seats[0]["username"].(string)
	has(t, said, "An agent of its own is safer", "Enter for shop-agent", "Where is this agent used?", "This project: "+shop+". It is used again next time\n",
		"This terminal session only. The choice ends with the session (default)", "All agents on this machine. It becomes the default", "make the agent shop-agent in acme",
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
	said, err = guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot-1", place: agentPlace{sessionID: "s-1"}}}, "1\n")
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
		"a member":         {false, "acme does not let members make agents yet (the directory says: tenant admin required). Ask an administrator, or choose another way:"},
		"an administrator": {true, "The directory made no agent: tenant admin required. Choose another way:"},
	} {
		t.Run(name, func(t *testing.T) {
			env, d, shop := inShop(t)
			d.orgs[0].IsAdmin, d.refuse = c.admin, no
			said, err := guide(t, seatGuide{env: env}, "1\nbot\n2\n1\n2\n1\n")
			if err != nil {
				t.Fatalf("%v\n%s", err, said)
			}

			before, after, asked := strings.Cut(said, c.want)
			if !asked || !strings.Contains(before, "1) A new agent") || strings.Contains(after, "A new agent") || strings.Contains(after, "Where is") {
				t.Errorf("it says:\n%s", said)
			}

			has(t, after, "1) Nobody now. I ask an administrator for an enrollment URL (default)", "2) My own account", "use the profile sso for the agents that you start in this terminal", "Go ahead?")
			if chosenIn(t, "tab-1", shop) != "sso" || !slices.Equal(profile.List(), []string{"sso"}) || len(d.seats) != 0 {
				t.Errorf("profiles %v, seats %v", profile.List(), d.seats)
			}
		})
	}

	env, d, _ := inShop(t)
	d.refuse = func(w http.ResponseWriter) {
		writeJSONAnswer(w, http.StatusConflict, map[string]any{"error": "too many", "code": "sponsor_seat_limit", "limit": 50})
	}
	said, err := guide(t, seatGuide{env: env}, "1\nbot\n1\n1\n\n")
	if _, after, _ := strings.Cut(said, "Go ahead?"); err != nil || !strings.Contains(after, "50 agents for each member") || !strings.Contains(after, "agent list") || !strings.Contains(after, "2) My own account") {
		t.Errorf("at the limit: %v\n%s", err, said)
	}

	env, d, shop := inShop(t)
	d.refuse = no
	said, err = guide(t, seatGuide{env: env}, "\n\n\n\n\n")
	has(t, said, "parley setup")
	if _, serr := os.Stat(filepath.Join(shop, profile.ProjectFile)); err != nil || serr == nil {
		t.Errorf("nobody: %v, %v", err, serr)
	}

	said, err = guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot", place: agentPlace{project: true}}}, "1\n\n")
	if err != nil || !strings.Contains(said, "tenant admin required") || !strings.Contains(said, "parley setup") {
		t.Errorf("with flags: %v\n%s", err, said)
	}

	// An organization that was made for the agent stays, and is named.
	env, d, _ = inShop(t)
	d.orgs, d.refuse = nil, no
	f, _, err := profile.Load("sso")
	if err != nil {
		t.Fatal(err)
	}

	f.Tenant = ""
	if err := profile.Save(f); err != nil {
		t.Fatal(err)
	}

	said, err = guide(t, seatGuide{env: reread(env)}, "1\nTeam\nbot\n1\n1\n\n")
	if err != nil || len(d.orgs) != 1 || !strings.Contains(said, "The organization Team is made. ") {
		t.Errorf("after an organization: %v\n%s", err, said)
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
	said, err := guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot", place: agentPlace{project: true}}}, "1\n")
	if err != nil || !strings.Contains(said, "Go ahead?") || strings.Contains(said, "Who acts") || chosenIn(t, "", shop) != "bot" {
		t.Errorf("%v; the project acts as %s\n%s", err, chosenIn(t, "", shop), said)
	}

	// The flags are no yes: a wrong name makes no seat.
	said, err = guide(t, seatGuide{env: env, given: seatAnswers{agent: "bto", place: agentPlace{project: true}}}, "2\n")
	if err != nil || len(d.minted) != 1 || chosenIn(t, "", shop) != "bot" {
		t.Errorf("a no: %v\n%s", err, said)
	}

	// One flag: the other question is asked too.
	said, err = guide(t, seatGuide{env: env, given: seatAnswers{agent: "red"}}, "2\n1\n")
	if err != nil || strings.Contains(said, "Who acts") || chosenIn(t, "tab-1", shop) != "red" {
		t.Errorf("%v\n%s", err, said)
	}

	for name, given := range map[string]seatAnswers{
		"nobody to say yes":  {agent: "blue", place: agentPlace{project: true}},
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

	said, err := guide(t, seatGuide{env: env}, "1\nTeam\nbot\n1\n1\n")
	if err != nil || len(d.orgs) != 1 || chosenIn(t, "", shop) != "bot" {
		t.Errorf("%v, %v\n%s", err, d.orgs, said)
	}

	has(t, said, "make the organization Team, with you as its admin", "make the agent bot in Team")
}

// Both guides offer the machine, last, and name what was the default.
func TestSeatGuideForTheMachine(t *testing.T) {
	env, _, _ := inShop(t)
	said, err := guide(t, seatGuide{env: env, setup: &setupFirst{}}, "1\nbot\n3\n1\n")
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

	if _, err := guide(t, seatGuide{env: env, given: seatAnswers{own: true, place: agentPlace{use: true}}}, "1\n"); err != nil {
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

	has(t, said, "One project: I type its directory. It is used again next time\n", "there is no such directory", "Enter for my-agent")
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

	given := seatAnswers{own: true}
	if _, err := guides(nil, false, given); !errors.Is(err, errNobodyToAsk) {
		t.Errorf("nobody to ask: %v", err)
	}

	for want, c := range map[bool][]any{true: {answers(""), false}, false: {answers(""), true}} {
		if got, err := guides(c[0].(*prompt), c[1].(bool), seatAnswers{}); got != want || err != nil {
			t.Errorf("--no-guide=%v: %v, %v", c[1], got, err)
		}
	}

	t.Setenv("CLAUDECODE", "1")
	if err := cmdLogin(context.Background(), []string{"--agent", "bot", "--project"}); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("in an agent session: %v", err)
	}

	if got, err := guides(answers(""), false, seatAnswers{}); got || err != nil {
		t.Errorf("an agent session with a terminal only signs in: %v, %v", got, err)
	}
}

// Where an agent acts, `parley login` is for the person who made it.
func TestLoginIsForThePerson(t *testing.T) {
	env, _, shop := inShop(t)
	if _, err := guide(t, seatGuide{env: env, given: seatAnswers{agent: "bot", place: agentPlace{project: true}}}, "1\n"); err != nil {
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
	var where bytes.Buffer
	if got, _ := guideStart(context.Background(), plugin.EnvFromProcess(), nil, &where); where.String() != "You sign in at "+got.Directory+", with the profile "+got.Profile.Name+".\n" || got.Directory == "" {
		t.Errorf("before the sign-in: %q", where.String())
	}

	got, err := personHere(context.Background(), plugin.EnvFromProcess(), nil)
	if err != nil || got.Profile.Name != "statefs-io" {
		t.Fatalf("%s, %v", got.Profile.Name, err)
	}

	if _, err := os.Stat(profile.DefaultPinPath()); err == nil {
		t.Error("it is the machine's default")
	}

	// A setup that was stopped left a profile for another statefs, and nothing
	// is chosen: that one is signed in, not statefs.io.
	isolatedProfiles(t)
	plugin.SetProfileFlag("")
	if err := profile.Create(profile.File{Version: profile.Version, Name: "mine", Directory: "https://directory.example.com", Network: profile.Network{Scope: "any"},
		Auth: profile.Auth{Kind: profile.AuthOIDC, Issuer: "https://id.example.com", ClientID: "parley"}}); err != nil {
		t.Fatal(err)
	}

	if got, err := personHere(context.Background(), plugin.EnvFromProcess(), nil); err != nil || got.Profile.Name != "mine" {
		t.Errorf("after a setup that was stopped: %s, %v", got.Profile.Name, err)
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
		"so has this terminal":      {agentPlace{session: true, terminal: true, sessionID: "tab-1"}, seatAnswers{agent: "bot", place: agentPlace{session: true}}, "This terminal session uses " + old + lost},
		"so has that session":       {agentPlace{session: true, sessionID: "s-9"}, seatAnswers{agent: "bot", place: agentPlace{session: true, sessionID: "s-9"}}, "That session uses " + old + lost},
		"the machine":               {agentPlace{project: true}, seatAnswers{agent: "bot", place: agentPlace{use: true}}, "The agents on this machine use your own account" + lost},
		"an agent that is there":    {agentPlace{}, seatAnswers{agent: "old", place: agentPlace{project: true}}, "The agent " + old + " does not see its channels, except the ones that it has access to already."},
		"the same agent again":      {agentPlace{project: true}, seatAnswers{agent: "old", place: agentPlace{project: true}}, ""},
		"their own account":         {agentPlace{project: true}, seatAnswers{own: true, place: agentPlace{project: true}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			_ = os.Remove(profile.SessionFile("tab-1", "terminal-profile"))
			c.pin.dir = profile.PinDir(dir)
			if err := c.pin.put("old"); err != nil {
				t.Fatal(err)
			}

			if err := c.given.check("login"); err != nil {
				t.Fatal(err)
			}

			plan, err := seatGuide{env: env, given: c.given, p: answers("")}.ask(context.Background())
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

// An agent can have a terminal of its own. No caller of the guide lets it
// answer for the person.
func TestSeatGuideIsNotForAnAgent(t *testing.T) {
	env, d, shop := inShop(t)
	t.Setenv("CLAUDECODE", "1")
	for _, g := range []seatGuide{{env: env}, {env: env, setup: &setupFirst{}}, {env: env, given: seatAnswers{own: true, place: agentPlace{use: true}}}} {
		said, err := guide(t, g, "2\n3\n1\n")
		if !errors.Is(err, plugin.ErrActAsRefused) || said != "" || len(d.seats) != 0 || chosenIn(t, "tab-1", shop) != "sso" {
			t.Errorf("%v\n%s", err, said)
		}
	}
}

// An agent for the whole machine is no answer for a new project: the person is
// asked there too, and can keep it.
func TestSeatGuideWhereTheMachineHasAnAgent(t *testing.T) {
	env, d, shop := inShop(t)
	if _, err := create(t, env, "all", "--default"); err != nil {
		t.Fatal(err)
	}

	all := d.seats[0]["username"].(string)
	said, err := guide(t, seatGuide{env: env}, "\n")
	if err != nil || len(d.seats) != 1 || strings.Contains(said, "Where is") || chosenIn(t, "", shop) != "all" {
		t.Errorf("%v\n%s", err, said)
	}

	has(t, said, "1) Use "+all+", as everywhere on this machine (default)", "2) A new agent", "Nothing changed.")
	if said, err = guide(t, seatGuide{env: env}, "2\nbot\n1\n\n"); err != nil || chosenIn(t, "", shop) != "bot" {
		t.Errorf("a new one: %v\n%s", err, said)
	}

	if err := profile.UseDefault("sso"); err != nil { // what inProject checks
		t.Fatal(err)
	}
}

func TestProfileUseForATerminalSession(t *testing.T) {
	_, _, shop := inShop(t)
	if err := profileCreate([]string{"c", "--directory", "http://127.0.0.1:1", "--auth", "keypair"}); err != nil {
		t.Fatal(err)
	}

	agentIn := func(tab string) string {
		s, err := profile.Select(profile.Inputs{Session: "s-1", Terminal: []string{tab}, CWD: shop})
		if err != nil {
			t.Fatal(err)
		}

		return s.Name
	}
	use := func(args ...string) {
		t.Helper()
		captureStdout(t, func() {
			if err := profileUse(append([]string{"c", "--session"}, args...)); err != nil {
				t.Error(err)
			}
		})
	}

	use("--session-id", "tab-1") // one session, by its id: not for the agents in the tab
	if got := agentIn("tab-1"); got != "sso" {
		t.Errorf("with an id: %s", got)
	}

	use()
	if one, other := agentIn("tab-1"), agentIn("tab-2"); one != "c" || other != "sso" {
		t.Errorf("at a prompt: %s, and in another terminal %s", one, other)
	}
}

// Who a project, a terminal or the machine acts as is for a person to say. An
// agent chooses for its own session.
func TestProfileUseIsForAPerson(t *testing.T) {
	_, _, shop := inShop(t)
	if err := profileCreate([]string{"c", "--directory", "http://127.0.0.1:1", "--auth", "keypair"}); err != nil {
		t.Fatal(err)
	}

	wide := [][]string{{"c"}, {"c", "--project"}, {"c", "--session", "--session-id", "s-other"}, {"c", "--session", "--project"}}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
	for _, args := range wide {
		if err := profileUse(args); !errors.Is(err, plugin.ErrActAsRefused) || strings.Contains(err.Error(), "PARLEY_PROFILE") {
			t.Errorf("an agent, %v: %v", args, err)
		}
	}

	if chosenIn(t, "s-own", shop) != "sso" || chosenIn(t, "s-other", shop) != "sso" {
		t.Error("a refused choice changed something")
	}

	captureStdout(t, func() {
		if err := errors.Join(profileUse([]string{"c", "--session"}), profileUse([]string{"c", "--session", "--session-id", "s-own"})); err != nil {
			t.Error(err)
		}
	})
	if chosenIn(t, "s-own", shop) != "c" || chosenIn(t, "s-other", shop) != "sso" {
		t.Error("an agent cannot choose for its own session")
	}

	// PARLEY_SESSION on one command does not make another session its own.
	t.Setenv("PARLEY_SESSION", "s-other")
	if err := profileUse([]string{"c", "--session", "--session-id", "s-other"}); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("another session by PARLEY_SESSION: %v", err)
	}

	said := captureStdout(t, func() {
		if err := profileUse([]string{"sso", "--session"}); err != nil {
			t.Error(err)
		}
	})
	if chosenIn(t, "s-other", t.TempDir()) != "sso" || chosenIn(t, "s-own", t.TempDir()) != "sso" || !strings.Contains(said, "note: PARLEY_SESSION is s-other") {
		t.Errorf("it is not the session of the agent:\n%s", said)
	}

	if err := profileUse([]string{"c", "--session"}); err != nil || chosenIn(t, "s-other", shop) != "sso" || chosenIn(t, "s-own", shop) != "c" {
		t.Errorf("%v: the other session uses %s", err, chosenIn(t, "s-other", shop))
	}

	t.Setenv("PARLEY_SESSION", "")

	// The default of the machine is for a person, or for their script.
	if err := profileCreate([]string{"d", "--directory", "http://127.0.0.1:1", "--auth", "keypair", "--use"}); !errors.Is(err, plugin.ErrActAsRefused) || profileTaken("d") {
		t.Errorf("an agent makes the default: %v", err)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	hasTerminal = func() bool { return false }
	if err := profileUse([]string{"c"}); err == nil || !strings.Contains(err.Error(), "A script sets PARLEY_PROFILE=c") {
		t.Errorf("a script: %v", err)
	}

	for _, args := range append(wide, []string{"c", "--session"}) {
		if err := profileUse(args); !errors.Is(err, plugin.ErrActAsRefused) {
			t.Errorf("without a terminal, %v: %v", args, err)
		}
	}
}

// What the directory wrote cannot draw on the terminal.
func TestSeatGuideCleansTheDirectorysWords(t *testing.T) {
	env, d, _ := inShop(t)
	d.refuse = func(w http.ResponseWriter) {
		writeCode(w, http.StatusForbidden, "", "no\x1b[2J\x1b]0;title\a\rmore")
	}
	said, err := guide(t, seatGuide{env: env}, "1\nbot\n1\n1\n\n")
	if err != nil || strings.ContainsAny(said, "\x1b\a\r") || !strings.Contains(said, "more") {
		t.Errorf("%v\n%q", err, said)
	}

	const bad = "red\x1b[2J"
	plan := seatPlan{who: signInAttach, have: seatChoice{agent: bad}, place: agentPlace{project: true, dir: t.TempDir()}}
	out := agentLabel(plugin.AgentSeat{Username: bad, Labels: map[string]string{"made_on": bad}}, false) + strings.Join(append(plan.lines(env), plan.notes(env)...), "")
	if strings.Contains(out, "\x1b") || strings.Count(out, "red[2J") < 4 {
		t.Errorf("%q", out)
	}
}

// The summary says who else uses the choice, and who does not.
func TestSeatGuideNotes(t *testing.T) {
	env, _, shop := inShop(t)
	project := seatPlan{who: signInLogin, place: agentPlace{project: true, dir: shop}}
	if err := os.MkdirAll(filepath.Join(shop, ".git", "worktrees", "wt"), 0o755); err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(project.notes(env), ""); !strings.Contains(got, shop+" is the main checkout. Its worktrees use it too, from their next command.") || strings.Contains(got, "and sessions") {
		t.Errorf("worktrees: %s", got)
	}

	if got := strings.Join(project.lines(env), ""); !strings.Contains(got, "kept out of git commits") {
		t.Errorf("a new file: %s", got)
	}

	if err := profile.PinProject(shop, "sso"); err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(project.lines(env), ""); strings.Contains(got, "kept out") || !strings.Contains(got, "there already") {
		t.Errorf("a file that git can track: %s", got)
	}

	t.Setenv("TMUX", "")
	t.Setenv("STY", "")
	here := seatPlan{who: signInLogin, place: agentPlace{session: true, terminal: true, sessionID: "tab-1", dir: shop}}
	if got := strings.Join(here.notes(env), ""); strings.Contains(got, "pane") {
		t.Errorf("a plain terminal: %s", got)
	}

	t.Setenv("TMUX", "/tmp/tmux-1/default,1,0")
	if got := strings.Join(here.notes(env), ""); !strings.Contains(got, "A new pane of tmux does not get this choice.") {
		t.Errorf("tmux: %s", got)
	}
}

// Ctrl+C before the first question is the person's stop, not a fault of the
// directory.
func TestSeatGuideStoppedBeforeTheFirstQuestion(t *testing.T) {
	env, _, _ := inShop(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := (seatGuide{env: env, p: answers(""), out: &out}).run(ctx); err != nil || !strings.Contains(out.String(), "nothing else changed") {
		t.Errorf("%v\n%s", err, out.String())
	}
}
