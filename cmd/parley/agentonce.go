package main

// agentonce.go is `parley agent create <name> --sign-in-once`, and the same
// for `parley login --agent NAME --sign-in-once`, the text guide, and the
// TUI's guide (CreateAgentOnce): a person signs in once to make an agent,
// and this machine keeps only the agent's key.
//
// Problem: `parley agent create` makes the agent from a profile that is
// signed in, and that profile keeps the person's sign-in (their refresh
// token) on the machine afterwards. On a machine that runs only agents,
// often set up by an admin, that sign-in is a door that is wider than the
// agent: whoever gets the machine can act as the person. An enrollment URL
// avoids the sign-in, but it is made in the console and opens more doors.
//
// Decision: sign in in memory (plugin.SignInOnce, oidcauth.NewInMemory),
// with the provider that the directory lists, as `profile create` finds
// it. No person profile is made or used. With that sign-in parley makes
// the seat, the key and the agent's profile exactly as `agent create`
// does (makeAgent), then revokes the refresh token at the provider when
// the provider can, and drops the tokens. The scopes leave out
// offline_access: nothing here refreshes later, so most providers then
// issue no refresh token at all.
//
// What the directory does with the agent does not change (statefs
// cluster/pkg/api/sponsors.go, inactiveSponsor): the agent is tied to the
// person. It ends when their seat ends, and it stops (403
// sponsor_inactive) while the person has not signed in anywhere for the
// directory's sponsor_max_idle (7 days by default). Their next sign-in, on
// any machine, starts it again. A sign-in that is not kept does not keep
// the agent going: the person signs in elsewhere, as they do anyway.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// AgentOnce is what CreateAgentOnce makes, and how it asks.
type AgentOnce struct {
	Name      string     // the agent, and its profile here
	Caps      []string   // nil: read, write and own
	Place     agentPlace // where it is used; zero: nowhere yet
	Directory string     // "": https://directory.statefs.io
	Org       string     // the organization (tenant slug); "": the only one, else ChooseOrg

	NoBrowser bool                                 // print the sign-in link, do not open a browser
	Prompt    io.Writer                            // where the sign-in speaks; nil: stderr
	Show      func(oidcauth.SignInPrompt)          // a UI that draws the sign-in itself (the TUI)
	ChooseOrg func(orgs []plugin.Org) (int, error) // the person has several; nil: they say --org

	provider *profile.Auth // the sign-in provider of a person's profile here at Directory; nil: the directory's list
}

// CreateAgentOnce signs the person in, in memory, makes the agent's seat,
// key and profile, puts it to use (Place), and ends the sign-in. It answers
// the agent's name at the directory. Nothing of the person's sign-in is on
// this machine afterwards, also when it fails. It is for the TUI's guide
// too: the TUI passes Show and ChooseOrg, and a Prompt of io.Discard.
func CreateAgentOnce(ctx context.Context, req AgentOnce, out io.Writer) (string, error) {
	caps, err := checkOnce(&req)
	if err != nil {
		return "", err
	}

	f, err := onceFile(ctx, req)
	if err != nil {
		return "", fmt.Errorf("agent create: %w", err)
	}

	opts := []oidcauth.Option{oidcauth.WithPrompt(os.Stderr)}
	if req.Prompt != nil {
		opts[0] = oidcauth.WithPrompt(req.Prompt)
	}

	if req.Show != nil {
		opts = append(opts, oidcauth.WithSignInPrompt(req.Show))
	}

	if req.NoBrowser {
		opts = append(opts, oidcauth.WithOpener(func(string) error { return errors.New("--no-browser") }))
	}

	// The agent's enrollment makes this process act as the agent; the
	// process acts as it did before when this ends (the TUI goes on).
	flag := plugin.ProfileFlag()
	defer plugin.SetProfileFlag(flag)

	env, _, err := plugin.SignInOnce(ctx, f, opts...)
	if err != nil {
		return "", fmt.Errorf("agent create: %w", err)
	}

	defer endOnce(ctx, env, out)
	if env, err = onceOrg(ctx, env, req.ChooseOrg); err != nil {
		return "", fmt.Errorf("agent create: %w", err)
	}

	agent, err := makeAgent(ctx, env, req.Name, caps, req.Place)
	if err != nil {
		return "", fmt.Errorf("agent create: %w", err)
	}

	return agent, nil
}

// checkOnce refuses what parley can see is wrong, before the sign-in.
func checkOnce(req *AgentOnce) ([]string, error) {
	if err := notForAgent("a new agent seat"); err != nil {
		return nil, err
	}

	if err := checkAgentName(req.Name); err != nil {
		return nil, fmt.Errorf("agent create: %w. Choose another name", err)
	}

	if req.Caps == nil {
		req.Caps = agentCaps
	}

	caps, err := checkCaps("agent create", strings.Join(req.Caps, ","))
	if err != nil {
		return nil, err
	}

	if req.Directory != "" {
		if err := checkDirectory(req.Directory); err != nil {
			return nil, fmt.Errorf("agent create: --directory: %w", err)
		}
	}

	return caps, req.Place.check("agent create")
}

// onceFile is the person's profile, in memory only: the directory, its
// network, and the sign-in provider that the directory lists, as `parley
// profile create` finds it.
func onceFile(ctx context.Context, req AgentOnce) (profile.File, error) {
	directory := strings.TrimRight(req.Directory, "/")
	if directory == "" {
		directory = defaultDirectory
	}

	scope, err := chooseScope("", directory)
	if err != nil {
		return profile.File{}, err
	}

	var auth profile.Auth
	if req.provider != nil {
		auth = *req.provider
	} else {
		got, err := fillFromDirectory(ctx, netfence.Policy{Scope: scope}, directory, oidcDefaults{}, false)
		if err != nil {
			return profile.File{}, err
		}

		if auth, err = authFlags(profile.AuthOIDC, got.issuer, got.clientID, got.flow, got.scopes, 0); err != nil {
			return profile.File{}, err
		}
	}

	// Nothing refreshes this sign-in later, so it asks for no offline access.
	auth.Scopes = slices.DeleteFunc(slices.Clone(auth.Scopes), func(s string) bool { return s == "offline_access" })

	return profile.File{
		Version: profile.Version, Directory: directory, Tenant: strings.TrimSpace(req.Org),
		Network: profile.Network{Scope: string(scope)}, Auth: auth,
	}, nil
}

// onceOrg settles the organization that the agent is in: the one that was
// named, the person's only one, or the one that they choose.
func onceOrg(ctx context.Context, env plugin.Env, choose func([]plugin.Org) (int, error)) (plugin.Env, error) {
	if env.Tenant != "" {
		return env, nil
	}

	acct, err := plugin.ReadAccount(ctx, env)
	if accountless(err) {
		return env, errors.New("this directory has no accounts, so parley cannot see your organizations. Name the organization with --org <slug>")
	}

	if err != nil {
		return env, err
	}

	orgs := acct.Orgs()
	switch {
	case len(orgs) == 0:
		return env, errors.New("you are in no organization yet, and an agent needs one. Make one or join one first (parley org create, parley org join), then run this again")
	case len(orgs) == 1:
		env.Tenant = orgs[0].Slug
		return env, nil
	case choose == nil:
		return env, fmt.Errorf("you are in several organizations: %s. Say which one with --org <slug>", strings.Join(plugin.Slugs(orgs), ", "))
	}

	i, err := choose(orgs)
	if err != nil {
		return env, err
	}

	if i < 0 || i >= len(orgs) {
		return env, errors.New("no organization was chosen")
	}

	env.Tenant = orgs[i].Slug
	return env, nil
}

// endOnce ends the sign-in, and says so.
func endOnce(ctx context.Context, env plugin.Env, out io.Writer) {
	if err := plugin.EndSignInOnce(ctx, env); err != nil {
		fmt.Fprintf(out, "note: the sign-in provider did not take back your sign-in (%v). This machine does not keep it, and it ends by itself\n", err)
		return
	}

	fmt.Fprintln(out, "your sign-in is ended, and this machine does not keep it")
}

// orgChooser asks at the terminal which organization the agent is in.
func orgChooser(p *prompt) func([]plugin.Org) (int, error) {
	if p == nil {
		return nil
	}

	return func(orgs []plugin.Org) (int, error) {
		choices := make([]choice, len(orgs))
		for i, o := range orgs {
			choices[i].Label = o.Slug
			if o.DisplayName != "" {
				choices[i].Label += " (" + plainText(o.DisplayName) + ")"
			}
		}

		return p.choose("Which organization is the agent in?", choices)
	}
}

// agentCreateOnce is `parley agent create <name> --sign-in-once`, after
// its flags.
func agentCreateOnce(ctx context.Context, req AgentOnce, p *prompt, out io.Writer) error {
	req.ChooseOrg = orgChooser(p)
	agent, err := CreateAgentOnce(ctx, req, out)
	if err != nil {
		return err
	}

	sayOnce(agent, req, out)
	return nil
}

// sayOnce is what there is now, and what the person needs to know.
func sayOnce(agent string, req AgentOnce, out io.Writer) {
	fmt.Fprintf(out, "the agent %s is ready. Its key is in the profile %s, and it is the only sign-in that this machine keeps\n", plainText(agent), req.Name)
	req.Place.say(req.Name, out)
	if req.Place.session {
		fmt.Fprintf(out, "the seat ends when the session does not use it for %d days\n", int(sessionSeatIdle.Hours())/24)
	}

	fmt.Fprintln(out, "it sees the channels it makes, and the ones you give it: parley grant <channel> --user <the agent's name above> --access read,write")
	fmt.Fprintln(out, sponsorNote)
	fmt.Fprintln(out, "to see or end your agents, use parley where you keep your sign-in: parley agent list, parley agent remove <agent>")
}

// sponsorNote is the directory's rule for an agent that a person made, in
// plain words.
const sponsorNote = "the agent is tied to you: it ends when you leave the organization. It stops when you have not signed in for some time (7 days, unless the directory says otherwise), and it works again when you sign in on any machine: parley whoami with your own profile"

// onceFlags are --sign-in-once and the flags that go with it only.
type onceFlags struct {
	on        bool
	directory string
	org       string
	noBrowser bool
}

func (o *onceFlags) flags(fs *flag.FlagSet) {
	fs.BoolVar(&o.on, "sign-in-once", false, "sign in only to make the agent: this machine keeps the agent's key, and not your sign-in")
	fs.StringVar(&o.directory, "directory", "", "with --sign-in-once: the statefs directory (default "+defaultDirectory+")")
	fs.StringVar(&o.org, "org", "", "with --sign-in-once: the organization (tenant slug) of the agent, when you are in several")
	fs.BoolVar(&o.noBrowser, "no-browser", false, "with --sign-in-once: print the sign-in link instead of opening a browser")
}

// check refuses a flag of --sign-in-once without it.
func (o onceFlags) check(fs *flag.FlagSet, what string) error {
	if o.on {
		return nil
	}

	var only []string
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "directory" || f.Name == "org" || f.Name == "no-browser" {
			only = append(only, "--"+f.Name)
		}
	})
	if len(only) > 0 {
		return fmt.Errorf("%s: %s goes with --sign-in-once only", what, strings.Join(only, ", "))
	}

	return nil
}

func (o onceFlags) request(env plugin.Env, name string, caps []string, place agentPlace) AgentOnce {
	req := AgentOnce{Name: name, Caps: caps, Place: place, Directory: o.directory, Org: o.org, NoBrowser: o.noBrowser}
	return onceHere(env, req)
}

// onceHere fills what the person did not say from the profile in use here: its
// directory, and, for a person's profile there, its sign-in provider. A
// machine with no profile signs in at statefs.io.
func onceHere(env plugin.Env, req AgentOnce) AgentOnce {
	if env.Refused != nil || !env.Profile.Named() || env.Directory == "" {
		return req
	}

	if req.Directory == "" {
		req.Directory = env.Directory
	}

	// The block is read as the profile's own sign-in reads it (a secret in it
	// is refused), and then built again: onceFile changes its scopes.
	if _, err := env.Profile.File.OIDC(); err == nil && plugin.SameDirectory(env.Directory, req.Directory) {
		a := env.Profile.File.Auth
		req.provider = &profile.Auth{Kind: a.Kind, Issuer: a.Issuer, ClientID: a.ClientID, Scopes: slices.Clone(a.Scopes), Flow: a.Flow, RedirectPort: a.RedirectPort}
	}

	return req
}

// directory is where the person signs in.
func (r AgentOnce) directory() string {
	if d := strings.TrimRight(r.Directory, "/"); d != "" {
		return d
	}

	return defaultDirectory
}

// signedInHere says that a person's profile on this machine keeps a sign-in
// at directory already; at any directory, for "".
func signedInHere(directory string) bool {
	for _, name := range personProfiles(directory) {
		if _, err := os.Stat(filepath.Join(profile.PathsFor(name).Root, "tokens", "oidc.json")); err == nil {
			return true
		}
	}

	return false
}

// onceAsk is `parley login --sign-in-once`, and the choice of the guide
// that does the same: the name and the place, one yes, then the agent.
type onceAsk struct {
	env   plugin.Env
	p     *prompt
	out   io.Writer
	given seatAnswers
	req   AgentOnce
}

// first is the question before a sign-in that this machine would keep. It
// answers done when the person chose the sign-in once, and its outcome.
func (a onceAsk) first(ctx context.Context) (bool, error) {
	i, err := a.p.choose("Who acts in your agent sessions?", []choice{
		{Label: "I sign in first, then I choose: a new agent, one that I have, or my own account", Default: true},
		{Label: "A new agent, and do not keep my sign-in on this machine"},
	})
	switch {
	case errors.Is(err, errInterrupted), errors.Is(err, errNoAnswer):
		fmt.Fprintln(a.out, "\nNothing changed. To go on later: parley login")
		return true, nil
	case err != nil:
		return true, err
	case i == 0:
		return false, nil
	}

	return true, a.run(ctx)
}

// keep is the question of the accounts guide's "Make an agent", on a
// machine that keeps no sign-in: done when the person chose not to keep it,
// and the agent was made (or they stopped).
func (a onceAsk) keep(ctx context.Context) (bool, error) {
	i, err := a.p.choose("Does this machine keep your sign-in?", []choice{
		{Label: "No: sign in only to make the agent. This machine keeps the agent's key, not your sign-in", Default: true},
		{Label: "Yes: keep my sign-in here too, to make or change agents later"},
	})
	switch {
	case errors.Is(err, errInterrupted), errors.Is(err, errNoAnswer):
		return true, nil
	case err != nil:
		return true, err
	case i == 1:
		return false, nil
	}

	return true, a.run(ctx)
}

// run makes the agent. A person at a terminal answers what the flags did not,
// and says yes; a script gives --agent, and its sign-in is the yes.
func (a onceAsk) run(ctx context.Context) error {
	if err := notForAgent("a new agent seat"); err != nil {
		return err
	}

	if a.given.own {
		return errors.New("login: --sign-in-once makes a new agent. Give --agent NAME, not --own-account")
	}

	if a.p == nil || atTerminal("a choice of who acts in the agent sessions") != nil {
		if a.given.agent == "" {
			return errors.New("login: --sign-in-once needs --agent NAME here: there is nobody to ask for a name")
		}

		a.req.Name, a.req.Place = a.given.agent, a.given.place
		return agentCreateOnce(ctx, a.req, nil, a.out)
	}

	g := seatGuide{env: a.env, p: a.p, out: a.out, given: a.given}
	plan := seatPlan{who: signInAgent, place: a.given.place}
	err := a.plan(g, &plan)
	switch {
	case errors.Is(err, errInterrupted), errors.Is(err, errNoAnswer), err != nil && ctx.Err() != nil:
		fmt.Fprintln(a.out, "\nNo agent was made, and nothing changed. To go on later: parley login")
		return nil
	case err != nil:
		return err
	}

	// The organization is known after the sign-in.
	view := a.env
	view.Directory, view.Tenant = a.req.directory(), a.req.Org
	if view.Tenant == "" {
		view.Tenant = "your organization"
	}

	fmt.Fprintln(a.out, "\nparley will:")
	fmt.Fprintln(a.out, "  - sign you in at "+plainText(view.Directory)+", only to make the agent. This machine does not keep your sign-in")
	for _, line := range plan.lines(view) {
		fmt.Fprintln(a.out, "  - "+line)
	}

	for _, line := range plan.notes(view) {
		fmt.Fprintln(a.out, line)
	}

	fmt.Fprintln(a.out, "The agent stops when you have not signed in anywhere for some time (7 days, unless the directory says otherwise). Your next sign-in, on any machine, starts it again.")
	if no, err := a.p.choose("Go ahead?", []choice{{Label: "Yes"}, {Label: "No, change nothing"}}); err != nil || no == 1 {
		fmt.Fprintln(a.out, "\nNo agent was made, and nothing changed. To go on later: parley login")
		return nil
	}

	a.req.Name, a.req.Place = plan.name, plan.place
	return agentCreateOnce(ctx, a.req, a.p, a.out)
}

// plan is the name and the place, from the flags or asked.
func (a onceAsk) plan(g seatGuide, plan *seatPlan) error {
	if a.given.agent != "" {
		if err := checkAgentName(a.given.agent); err != nil {
			return fmt.Errorf("login: %w. Choose another name", err)
		}

		plan.name = a.given.agent
	} else if err := g.askNew(plan, false); err != nil {
		return err
	}

	if a.given.where() {
		return nil
	}

	return g.askWhere(plan)
}
