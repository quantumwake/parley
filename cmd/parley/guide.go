package main

// guide.go is `parley setup` with no arguments: a few questions for the
// person at the terminal, then the commands they would have typed.
//
//  1. Which statefs: statefs.io (the default), or their own directory.
//     statefs.ai is listed and cannot be chosen: it is not open yet.
//  2. How this machine signs in. First in the list: the person logs in, and
//     the agents get a seat of their own that is tied to the person, a new one
//     or one that is there. Else the person's own account, or a key that an
//     organization's admin issued. "Not now" leaves the sign-in for later.
//  3. Which sessions parley is on for: all, chosen projects, or chosen
//     sessions.
//
// Every question comes before the first change, and nothing changes until
// the person confirms. Where parley is on is applied first, so no session
// is recorded that the person did not choose.
//
// It asks only on a terminal. Scripts and agents use the commands it names.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/scope"
)

// signInWay is how the machine signs in.
type signInWay string

const (
	signInLogin  signInWay = "login"  // a person, through the directory's sign-in provider
	signInKey    signInWay = "key"    // a keypair, enrolled with an admin's URL
	signInAgent  signInWay = "agent"  // a person, who then gives the agents here a key of their own
	signInAttach signInWay = "attach" // a person, who then takes an agent that they have already
	signInLater  signInWay = "later"  // not now
)

// onFor is the sessions parley is on for.
type onFor string

const (
	onEverywhere onFor = "all"
	onProjects   onFor = "projects"
	onSessions   onFor = "sessions"
)

// statefs.ai cannot be chosen yet, from the list or by its URL.
const (
	statefsAI = "statefs.ai"
	notYet    = "not available yet"
)

// setupPlan is what the person answered.
type setupPlan struct {
	Keep      string // the profile to keep using; "" makes one
	Directory string
	SignIn    signInWay
	EnrollURL string
	Agent     string // the agent to make after the login; "" makes none
	OnFor     onFor
}

// errNoAnswer ends the questions: the input closed, or three answers in a
// row were not usable. Nothing has changed then.
var errNoAnswer = errors.New("stopped: no usable answer. Nothing changed")

// errSetupNeedsTerminal is `parley setup` where nobody can answer.
var errSetupNeedsTerminal = errors.New(`parley setup asks questions, so it needs a terminal. Without one, use the commands:
  parley setup auto                                 add the hooks and the skill to each agent CLI
  parley profile create statefs-io --use            then: parley login
  parley profile create <name> --auth keypair --use then: parley enroll '<enrollment url>'
  parley scope off                                  then: parley enable --project, or parley scope on --session`)

// setupActions are the commands the plan runs. Tests replace them.
type setupActions struct {
	Hosts  func(ctx context.Context) error
	Create func(args []string) error
	Login  func(ctx context.Context, p *prompt) error
	Enroll func(ctx context.Context, url string) error
	Agent  func(ctx context.Context, p *prompt, name string) error
	Attach func(ctx context.Context, p *prompt) error
}

func realSetupActions() setupActions {
	return setupActions{
		Hosts:  func(ctx context.Context) error { return cmdSetup(ctx, []string{"auto"}) },
		Create: profileCreate,
		Login: func(ctx context.Context, p *prompt) error {
			return login(ctx, plugin.EnvFromProcess(), []oidcauth.Option{oidcauth.WithPrompt(os.Stderr)}, "", p, os.Stdout)
		},
		Enroll: func(ctx context.Context, url string) error { return cmdEnroll(ctx, []string{url}) },
		Agent: func(ctx context.Context, p *prompt, name string) error {
			return runAgent(ctx, []string{"create", name, "--use"}, p, os.Stdout)
		},
		Attach: func(ctx context.Context, p *prompt) error {
			return runAgent(ctx, []string{"attach", "--use"}, p, os.Stdout)
		},
	}
}

// guidedSetup asks, confirms, then does what was asked.
func guidedSetup(ctx context.Context, p *prompt, do setupActions, w io.Writer) error {
	if p == nil {
		return errSetupNeedsTerminal
	}

	plan, err := askSetup(p, plugin.EnvFromProcess())
	if err != nil {
		return err
	}

	fmt.Fprintln(p.out, "\nparley will:")
	for _, line := range plan.lines() {
		fmt.Fprintln(p.out, "  - "+line)
	}

	yes, err := p.choose("Go ahead?", []choice{{Label: "Yes"}, {Label: "No, change nothing"}})
	if err != nil {
		return err
	}

	if yes != 0 {
		fmt.Fprintln(w, "nothing changed")
		return nil
	}

	return plan.apply(ctx, p, do, w)
}

// askSetup asks every question. It changes nothing.
func askSetup(p *prompt, env plugin.Env) (setupPlan, error) {
	var plan setupPlan
	if name := profileInUse(env); name != "" {
		i, err := p.choose("This machine already uses the profile "+name+" ("+orNone(env.Directory)+").",
			[]choice{{Label: "Keep it"}, {Label: "Set up another one"}})
		if err != nil {
			return plan, err
		}

		if i == 0 {
			plan.Keep = name
		}
	}

	if plan.Keep == "" {
		if err := plan.askSignIn(p); err != nil {
			return plan, err
		}
	}

	i, err := p.choose("Which agent sessions is parley on for? Parley records the sessions it is on for.", []choice{
		{Label: "All sessions on this machine"},
		{Label: "Only in projects I turn on"},
		{Label: "Only in sessions I turn on"},
	})
	if err != nil {
		return plan, err
	}

	plan.OnFor = []onFor{onEverywhere, onProjects, onSessions}[i]
	return plan, nil
}

// profileInUse is the profile this machine can already act with, or "". The
// layout from before profiles counts when a key is enrolled in it.
func profileInUse(env plugin.Env) string {
	if env.Profile.Err != nil {
		return ""
	}

	if env.Profile.Named() {
		return env.Profile.Name
	}

	if _, err := os.Stat(env.IdentityPath); env.IdentityPath == "" || err != nil {
		return ""
	}

	return profile.Legacy
}

// askSignIn asks which statefs, and how to sign in there.
func (plan *setupPlan) askSignIn(p *prompt) error {
	i, err := p.choose("Which statefs does parley use?", []choice{
		{Label: "statefs.io"},
		{Label: "My organization's own statefs"},
		{Label: statefsAI, Closed: notYet},
	})
	if err != nil {
		return err
	}

	plan.Directory = defaultDirectory
	if i == 1 {
		if plan.Directory, err = p.ask("The URL of its directory (https://...): ", checkDirectory); err != nil {
			return err
		}
	}

	i, err = p.choose("How does this machine sign in?", []choice{
		{Label: "Log in, then make a new agent for this machine. It has its own seat, tied to you. You must be the admin of your organization"},
		{Label: "Log in, then choose an agent that you already have"},
		{Label: "Log in, and let the agents here act with your own account"},
		{Label: "With an enrollment URL from your organization's admin"},
		{Label: "Not now"},
	})
	if err != nil {
		return err
	}

	plan.SignIn = []signInWay{signInAgent, signInAttach, signInLogin, signInKey, signInLater}[i]
	if plan.SignIn == signInAgent {
		free := freeAgentName()
		plan.Agent, err = p.ask("A name for the agent (Enter for "+free+"): ", func(s string) error {
			if s == "" {
				return nil
			}

			return checkAgentName(s)
		})
		if plan.Agent == "" {
			plan.Agent = free
		}

		return err
	}

	if plan.SignIn != signInKey {
		return nil
	}

	plan.EnrollURL, err = p.ask("The enrollment URL: ", func(s string) error { return checkEnrollURL(s, plan.Directory) })
	return err
}

// freeAgentName is the name that parley suggests for an agent.
func freeAgentName() string {
	name := "my-agents"
	for n := 2; checkAgentName(name) != nil; n++ {
		name = "my-agents-" + strconv.Itoa(n)
	}

	return name
}

// checkAgentName accepts a name that the agent and its profile can both have.
func checkAgentName(name string) error {
	if err := plugin.ValidAgentName(name); err != nil {
		return err
	}

	if name == profile.Legacy || profileTaken(name) {
		return fmt.Errorf("this machine already has a profile %s (%s)", name, filepath.Dir(profile.PathsFor(name).Config))
	}

	return nil
}

// checkDirectory accepts an http or https URL with a host. A host of
// statefs.ai is refused, as it is in the list.
func checkDirectory(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("that is not a URL such as https://directory.example.com")
	}

	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == statefsAI || strings.HasSuffix(host, "."+statefsAI) {
		return errors.New(statefsAI + " is " + notYet + ".")
	}

	return nil
}

// checkEnrollURL accepts an enrollment URL for directory, or a bare token.
// With no directory to compare with, the URL chooses it: then it must be one
// that checkDirectory takes, over https unless it is this machine.
// It never repeats the URL: the URL holds a secret.
func checkEnrollURL(s, directory string) error {
	req, err := enroll.ParseURL(s)
	if err != nil {
		return errors.New("that is not an enrollment URL")
	}

	if directory == "" {
		return checkNewDirectory(req.Directory)
	}

	if req.Directory != "" && !plugin.SameDirectory(req.Directory, directory) {
		return fmt.Errorf("that URL is for %s, not for %s", req.Directory, directory)
	}

	return nil
}

// checkNewDirectory is checkDirectory for an address that came in a URL: a
// secret goes there, so plain http is for this machine only.
func checkNewDirectory(s string) error {
	if s == "" {
		return errors.New("paste the whole enrollment URL, with its address")
	}

	if err := checkDirectory(s); err != nil {
		return err
	}

	u, _ := url.Parse(s)
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("that URL is not safe: it uses http, not https, for %s", u.Hostname())
	}

	return nil
}

// lines say what the plan does, one change each. Never the enrollment URL.
func (plan setupPlan) lines() []string {
	var out []string
	switch plan.OnFor {
	case onEverywhere:
		out = append(out, "be on for all sessions on this machine")
	case onProjects:
		out = append(out, "be off, except in projects you turn on")
	case onSessions:
		out = append(out, "be off, except in sessions you turn on")
	}

	out = append(out, "add its hooks and skill to each agent CLI it finds")
	if plan.Keep != "" {
		return append(out, "keep the profile "+plan.Keep)
	}

	switch plan.SignIn {
	case signInLogin:
		out = append(out, "log in at "+plan.Directory)
	case signInKey:
		out = append(out, "enroll a key at "+plan.Directory)
	case signInAgent:
		out = append(out, "log in at "+plan.Directory, "make the agent "+plan.Agent+" with a key on this machine, and use it here")
	case signInAttach:
		out = append(out, "log in at "+plan.Directory, "ask which of your agents to use, and make a key of it on this machine")
	case signInLater:
		out = append(out, "not sign in now")
	}

	return out
}

// apply does what the plan says. Where parley is on comes first.
func (plan setupPlan) apply(ctx context.Context, p *prompt, do setupActions, w io.Writer) error {
	if _, err := scope.SetMachine(plan.OnFor == onEverywhere); err != nil {
		return err
	}

	if err := do.Hosts(ctx); err != nil {
		return err
	}

	if err := plan.signIn(ctx, p, do); err != nil {
		return fmt.Errorf("%w\nparley is set up, but not signed in. Run `parley setup` again, or `parley whoami` to see why", err)
	}

	if err := plan.seat(ctx, p, do); err != nil {
		return fmt.Errorf("%w\nparley is set up and you are signed in, so the agents here act with your account for now", err)
	}

	fmt.Fprintln(w, plan.next())
	return nil
}

// seat gives the agents here a seat of their own, when that was the answer.
func (plan setupPlan) seat(ctx context.Context, p *prompt, do setupActions) error {
	switch {
	case plan.Keep != "":
		return nil
	case plan.SignIn == signInAgent:
		return do.Agent(ctx, p, plan.Agent)
	case plan.SignIn == signInAttach:
		return do.Attach(ctx, p)
	}

	return nil
}

// signIn makes the profile and signs in. The new profile is this process's
// from then on, whatever PARLEY_PROFILE or a project pin says.
func (plan setupPlan) signIn(ctx context.Context, p *prompt, do setupActions) error {
	if plan.Keep != "" || plan.SignIn == signInLater {
		return nil
	}

	auth := profile.AuthOIDC
	if plan.SignIn == signInKey {
		auth = profile.AuthKeypair
	}

	name, exists := profileFor(plan.Directory, auth)
	if exists {
		if err := profile.UseDefault(name); err != nil {
			return err
		}
	} else if err := do.Create([]string{name, "--directory", plan.Directory, "--auth", auth, "--use"}); err != nil {
		return err
	}

	plugin.SetProfileFlag(name)
	if plan.SignIn == signInKey {
		return do.Enroll(ctx, plan.EnrollURL)
	}

	return do.Login(ctx, p)
}

// profileFor names the profile for a directory and a way to sign in: the
// one this machine already has for both, else a free name.
func profileFor(directory, auth string) (name string, exists bool) {
	base := profileBase(directory)
	if auth == profile.AuthKeypair {
		base += "-key"
	}

	for n := 1; ; n++ {
		name = base
		if n > 1 {
			name += "-" + strconv.Itoa(n)
		}

		f, _, err := profile.Load(name)
		if err != nil {
			if !profileTaken(name) {
				return name, false
			}

			continue // a profile that cannot be read is never written over
		}

		kind := f.Auth.Kind
		if kind == "" {
			kind = profile.AuthKeypair
		}

		if plugin.SameDirectory(f.Directory, directory) && kind == auth {
			return name, true
		}
	}
}

// freeProfileName is a name that no profile has yet.
func freeProfileName(directory, auth string) string {
	base := profileBase(directory)
	if auth == profile.AuthKeypair {
		base += "-key"
	}

	name := base
	for n := 2; profileTaken(name); n++ {
		name = base + "-" + strconv.Itoa(n)
	}

	return name
}

// profileTaken says a profile of that name has a file, or a key that was left
// behind: a new profile would act with it.
func profileTaken(name string) bool {
	paths := profile.PathsFor(name)
	_, err := os.Stat(paths.Config)
	_, kerr := os.Stat(paths.IdentityPath(profile.File{}))
	return err == nil || kerr == nil
}

// profileBase is a profile name for a directory: statefs-io, or the host
// with dashes.
func profileBase(directory string) string {
	if directory == defaultDirectory {
		return "statefs-io"
	}

	u, err := url.Parse(directory)
	if err != nil || u.Hostname() == "" {
		return "statefs"
	}

	base := strings.NewReplacer(".", "-", ":", "-").Replace(strings.ToLower(u.Hostname()))
	if profile.ValidName(base) != nil {
		return "statefs"
	}

	return base
}

// next is what the person does now.
func (plan setupPlan) next() string {
	var out []string
	if plan.Keep == "" && plan.SignIn == signInLater {
		out = append(out, "To sign in later, run: parley setup")
	}

	switch plan.OnFor {
	case onProjects:
		out = append(out, "To turn parley on in a project, go to the project and run: parley enable --project")
	case onSessions:
		out = append(out, "To turn parley on in a session, type in that session: /parley-enable (or ask the agent to run: parley scope on --session)")
	}

	out = append(out, "Restart the agent sessions that are open. Then check with: parley whoami")
	return strings.Join(out, "\n")
}

// choice is one answer to a question.
type choice struct {
	Label  string
	Closed string // why it cannot be chosen; "" when it can
}

// tries is how many unusable answers a question takes.
const tries = 3

// choose asks a question with numbered answers. An empty line is the first.
func (p *prompt) choose(question string, choices []choice) (int, error) {
	ui := newPrinter(p.out)
	fmt.Fprintln(p.out, "\n"+ui.Strong(question))
	for i, c := range choices {
		note := ""
		switch {
		case c.Closed != "":
			note = " (" + c.Closed + ")"
		case i == 0:
			note = " (default)"
		}

		label := c.Label
		if c.Closed != "" {
			label = ui.Faint(label)
		}

		fmt.Fprintf(p.out, "  %s %s%s\n", ui.Accent(strconv.Itoa(i+1)+")"), label, ui.Faint(note))
	}

	for range tries {
		fmt.Fprintf(p.out, "Choose 1-%d: ", len(choices))
		line, err := p.line()
		if errors.Is(err, errInterrupted) {
			return 0, err
		}

		if err != nil && line == "" {
			return 0, errNoAnswer // a closed input is not "the default"
		}

		line = strings.TrimSpace(line)
		if line == "" {
			return 0, nil
		}

		n, err := strconv.Atoi(line)
		if err != nil || n < 1 || n > len(choices) {
			continue
		}

		if c := choices[n-1]; c.Closed != "" {
			fmt.Fprintf(p.out, "%s is %s.\n", c.Label, c.Closed)
			continue
		}

		return n - 1, nil
	}

	return 0, errNoAnswer
}

// ask reads one line that check accepts.
func (p *prompt) ask(question string, check func(string) error) (string, error) {
	for range tries {
		fmt.Fprint(p.out, question)
		line, err := p.line()
		if errors.Is(err, errInterrupted) {
			return "", err
		}

		if err != nil && line == "" {
			return "", errNoAnswer
		}

		line = strings.TrimSpace(line)
		if err := check(line); err != nil {
			fmt.Fprintln(p.out, err)
			continue
		}

		return line, nil
	}

	return "", errNoAnswer
}
