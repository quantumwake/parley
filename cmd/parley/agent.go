package main

// agent.go is `parley agent create`: a person who is signed in gives an
// agent a seat of its own, with its own key, and needs nobody to send an
// enrollment URL.
//
// Problem: an agent either acted with the person's whole account, or needed
// an enrollment URL that an admin made in the console. For a person who is
// a person who may make agents that is a detour through a web page.
//
// Decision: use the door the directory has for this (statefs RFC-0031,
// cluster/pkg/api/sponsors.go). The person's sign-in mints one invitation
// for one agent, and the enrollment that `parley enroll` does redeems it in
// the same command, on this machine. The directory decides who may do it
// and ties the agent to the person: it goes when their seat goes, and it
// stops while they stay away.
//
// The invitation is a secret. It is never printed, never in an argument of
// another process, and it ends when the command does.
//
// A seat with a key outlives the session that made it, so making and ending
// one is for a person at a terminal (atTerminal). That is a guard, not a
// boundary: a program that runs as the person can work around it. The
// directory is the boundary, and it cannot tell the two apart. So each
// invitation also says where it was made, and `parley agent list` shows it.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/procsession"
	"github.com/quantumwake/parley/pkg/profile"
)

const agentUsage = `usage: parley agent create <name> [--caps read,write,own] [--project | --session [<id>] | --default]
       parley agent create <name> --sign-in-once [--directory URL] [--org <slug>] [--no-browser] [--caps ...] [--project | --session [<id>] | --default]
       parley agent attach [<agent>] [--as <profile>] [--caps read,write,own] [--project | --session [<id>] | --default]
       parley agent list [--all]
       parley agent remove <agent> [--yes]`

// agentCaps is what an agent may hold at most. Never manage: an agent makes
// no agents.
var agentCaps = []string{"read", "write", "own"}

// enrollAgent makes the key in the agent's profile. Tests replace it.
var enrollAgent = enrollKey

// hasTerminal says a person can be here. Tests replace it.
var hasTerminal = procsession.HasTerminal

func cmdAgent(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(agentUsage)
	}

	return runAgent(ctx, args, promptFromTerminal(), os.Stdout)
}

func runAgent(ctx context.Context, args []string, p *prompt, out io.Writer) error {
	env := plugin.EnvFromProcess()
	switch args[0] {
	case "create":
		return agentCreate(ctx, env, args[1:], p, out)
	case "attach":
		return agentAttach(ctx, env, args[1:], p, out)
	case "list", "ls":
		return agentList(ctx, env, args[1:], out)
	case "remove", "rm":
		return agentRemove(ctx, env, args[1:], p, out)
	}

	return errors.New(agentUsage)
}

// atTerminal refuses an agent session, and a command with no terminal. No
// flag opens it: a flag is something the agent can type.
func atTerminal(what string) error {
	if host := plugin.AgentHost(); host != "" {
		return fmt.Errorf("%w: this is an agent session (%s), and %s is for a person. Ask the person to run it in their own terminal", plugin.ErrActAsRefused, host, what)
	}

	if !hasTerminal() {
		return fmt.Errorf("%w: %s is for a person, and there is no terminal here", plugin.ErrActAsRefused, what)
	}

	return nil
}

// notForAgent refuses an agent session that would change what other sessions
// use: who they act as, and where they record and read. A script can still
// change it, so this asks for no terminal.
func notForAgent(what string) error {
	if plugin.AgentHost() == "" {
		return nil
	}

	return atTerminal(what)
}

// agentProfileUsers says what uses the profile of env besides this session, or "".
// The layout from before profiles is the machine's.
func agentProfileUsers(env plugin.Env) string {
	if !env.Profile.Named() {
		return "this machine"
	}

	return profile.UsedBy(env.Profile.Name, ownSession(), mustGetwd())
}

// signIn is `parley login` for the profile. Tests replace it.
var signIn = func(ctx context.Context, env plugin.Env, p *prompt, out io.Writer) error {
	return login(ctx, env, []oidcauth.Option{oidcauth.WithPrompt(os.Stderr)}, "", p, out)
}

// signedIn signs the person in when the profile has no sign-in that works, and
// answers the profile as it is then. A failure after it leaves the sign-in.
func signedIn(ctx context.Context, env plugin.Env, p *prompt, out io.Writer) (plugin.Env, error) {
	needed, err := plugin.SignInNeeded(ctx, env)
	if err != nil || !needed {
		return env, err
	}

	fmt.Fprintf(out, "profile %s is not signed in, so that comes first\n", env.Profile.Name)
	if err := signIn(ctx, env, p, out); err != nil {
		return env, err
	}

	return reread(env), nil
}

// reread is env after a command changed the profile.
func reread(env plugin.Env) plugin.Env {
	now := plugin.EnvFromProcess()
	now.Self = env.Self
	return now
}

// agentPerson refuses a profile that cannot look after agents.
func agentPerson(env plugin.Env, what string) error {
	if err := personProfile(env, what); err != nil {
		return err
	}

	return hasOrg(env, what)
}

// personProfile refuses a profile that is not a person's.
func personProfile(env plugin.Env, what string) error {
	if env.Refused != nil {
		return env.Refused
	}

	if plugin.UsesOIDC(env) {
		return nil
	}

	// In a project that an agent has, the profile in use is the agent's.
	try := "<name>"
	if people := personProfiles(env.Directory); len(people) > 0 {
		try = people[0]
	}

	return fmt.Errorf("%s: profile %s signs in with a key. Only a person has agents: use a profile that signs in with `parley login` (parley --profile %s %s ...)", what, env.Profile.Label(), try, what)
}

// personProfiles are the profiles on this machine that sign a person in at
// the directory; at any, for "".
func personProfiles(directory string) []string {
	var out []string
	for _, name := range profile.List() {
		if f, _, err := profile.Load(name); err == nil && f.UsesOIDC() && (directory == "" || plugin.SameDirectory(f.Directory, directory)) {
			out = append(out, name)
		}
	}

	return out
}

// hasOrg refuses a profile that acts in no organization.
func hasOrg(env plugin.Env, what string) error {
	if env.Tenant == "" {
		return fmt.Errorf("%s: this profile uses no organization yet. Make one with `parley org create \"<its name>\"`, or choose one with `parley org use <slug>`. Then run this again", what)
	}

	return nil
}

// madeWhere is what the invitation says about where it was made. The
// directory keeps it with the agent, for the members of the organization.
func madeWhere() map[string]string {
	_, owner := procsession.Self()
	out := map[string]string{"made_with": "parley " + strings.TrimSpace(version), "made_in": madeIn(owner, os.Getpid())}
	if host, err := os.Hostname(); err == nil {
		out["made_on"] = host
	}

	if sid := plugin.HostSessionFromEnv(); sid != "" {
		out["made_in_session"] = sid
	}

	for k, v := range out {
		out[k] = v[:min(len(v), 64)] // the directory's limit
	}

	return out
}

// madeIn names the terminal, and says when it exists for this command alone: a
// person types in a terminal where a shell runs, and a program that gives
// itself a terminal (script, a pty) has none. It is a hint, not a proof.
func madeIn(owner procsession.Owner, self int) string {
	if owner.TTY != "" && owner.PID == self {
		return owner.Display() + " (opened for this command)"
	}

	return owner.Display()
}

// orgForAgent makes an organization for a person who just signed up: an agent
// needs one, and they would have to run the same command again after it.
func orgForAgent(ctx context.Context, env plugin.Env, p *prompt, out io.Writer) (plugin.Env, error) {
	if env.Tenant != "" || env.Refused != nil || !plugin.UsesOIDC(env) || p == nil || atTerminal("a new organization") != nil {
		return env, nil // agentCreate says what is missing
	}

	acct, err := plugin.EnsureAccount(ctx, env)
	if err != nil || len(acct.Orgs()) > 0 || !acct.CanCreate {
		return env, nil
	}

	name, err := p.ask("You have no organization yet, and an agent needs one. A name for it, such as My team: ", func(s string) error {
		if s == "" {
			return errors.New("type a name, or press Ctrl+C to stop")
		}

		return nil
	})
	if err != nil {
		return env, err
	}

	if err := orgCreate(ctx, env, []string{"--", name}, out); err != nil {
		return env, err
	}

	return reread(env), nil
}

// agentCreate makes the seat, and a profile on this machine that holds its
// key, and puts it to use (agentplace.go). Everything that can be refused
// here is refused before the directory is asked, and the directory is asked
// before a file is written. When a step fails, or the person stops it, the
// steps before it are undone.
func agentCreate(ctx context.Context, env plugin.Env, args []string, p *prompt, out io.Writer) error {
	name, rest := leadingArg(args)
	fs := flag.NewFlagSet("agent create", flag.ContinueOnError)
	capsFlag := fs.String("caps", strings.Join(agentCaps, ","), "what the agent may do: some of read,write,own (own: make channels)")
	var place agentPlace
	place.flags(fs)
	var once onceFlags
	once.flags(fs)
	if err := fs.Parse(joinSession(rest)); err != nil {
		return err
	}

	if name == "" && fs.NArg() == 1 {
		name = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return fmt.Errorf("agent create: unexpected %q", fs.Arg(0))
	}

	if name == "" {
		return errors.New(agentUsage)
	}

	if err := once.check(fs, "agent create"); err != nil {
		return err
	}

	if once.on {
		return agentCreateOnce(ctx, once.request(env, name, splitCaps(*capsFlag), place), p, out)
	}

	caps, err := checkAgent(env, name, *capsFlag)
	if err != nil {
		return err
	}

	if err := place.check("agent create"); err != nil {
		return err
	}

	if err := atTerminal("a new agent seat"); err != nil {
		return place.forPerson(err, env, "agent create", args)
	}

	if env, err = signedIn(ctx, env, p, out); err != nil {
		return fmt.Errorf("agent create: %w", err)
	}

	if env, err = orgForAgent(ctx, env, p, out); err != nil {
		return err
	}

	if err := hasOrg(env, "agent create"); err != nil {
		return err
	}

	agent, err := makeAgent(ctx, env, name, caps, place)
	if err != nil {
		return fmt.Errorf("agent create: %w", err)
	}

	fmt.Fprintf(out, "the agent %s is ready. Its key is in the profile %s\n", plainText(agent), name)
	place.say(name, out)
	if place.session {
		fmt.Fprintf(out, "the seat ends when the session does not use it for %d days\n", int(sessionSeatIdle.Hours())/24)
	}

	fmt.Fprintln(out, "it sees the channels it makes, and the ones you give it: parley grant <channel> --user <the agent's name above> --access read,write")
	fmt.Fprintf(out, "the agent is tied to you: it ends when you leave %s, and it stops when parley has not used your sign-in (profile %s) for some time\n", env.Tenant, env.Profile.Name)
	fmt.Fprintf(out, "to see your agents: parley --profile %s agent list\nto end one:         parley --profile %s agent remove <agent>\n", env.Profile.Name, env.Profile.Name)
	return nil
}

// makeAgent makes the seat, the key and the profile, and puts the agent to
// use. It answers the agent's name at the directory. When it fails, nothing
// that it made stays, or the error names what does.
func makeAgent(ctx context.Context, env plugin.Env, name string, caps []string, place agentPlace) (string, error) {
	inv, err := plugin.InviteAgent(ctx, env, name, caps, madeWhere(), place.idle())
	if de := (*plugin.DirectoryError)(nil); err != nil && !errors.As(err, &de) && !errors.Is(err, plugin.ErrNoAccounts) {
		return "", fmt.Errorf("%w\nNo agent was made. If the directory made an invitation, it ends by itself in some minutes", err) // its answer did not arrive
	}

	if err != nil {
		return "", agentRefusal(env, err)
	}

	if err := agentProfile(env, name); err != nil {
		endInvitation(ctx, env, inv)
		return "", err
	}

	agent, err := enrollAgent(ctx, name, caps, inv.Token)
	if err == nil && place.session {
		err = plugin.MarkSessionSeat(name)
	}

	if err == nil {
		err = ctx.Err() // stopped while the last step ran
	}

	if err == nil {
		err = place.put(name)
	}

	if err != nil {
		return "", undoAgent(ctx, env, name, inv, err)
	}

	return agent, nil
}

// agentProfile makes the profile for an agent's key. The agent talks to the
// same directory over the same network rules. statefs.ai and the environment
// override are the person's own choices, so they are not copied.
func agentProfile(env plugin.Env, name string) error {
	person, err := personFile(env)
	if err != nil {
		return err
	}

	return profile.Create(profile.File{
		Version: profile.Version, Name: name, Edition: person.Edition,
		Directory: env.Directory, Tenant: env.Tenant, Network: person.Network,
		Auth: profile.Auth{Kind: profile.AuthKeypair},
	})
}

// personFile is the profile of the person who makes the agent. A sign-in in
// memory has no file: its profile is only in env (agentonce.go).
func personFile(env plugin.Env) (profile.File, error) {
	if plugin.SignedInOnce(env) {
		return env.Profile.File, nil
	}

	f, _, err := profile.Load(env.Profile.Name)
	return f, err
}

// enrollKey redeems token: it makes a key in the profile and checks it with
// one exchange. From here on, this process acts with that profile. It is
// `parley enroll` without its words, which are for a person with a URL.
func enrollKey(ctx context.Context, prof string, caps []string, token string) (string, error) {
	plugin.SetProfileFlag(prof)
	env := plugin.EnvFromProcess()
	req, err := plugin.EnrollTarget(env, enroll.Request{Token: token})
	if err != nil {
		return "", err
	}

	client := env.HTTPClient(30 * time.Second)
	res, err := enroll.Enroll(ctx, req, enroll.Options{Path: enrollOutDefault(env), Caps: caps, HTTP: client})
	if err != nil {
		return "", err
	}

	if _, err := enroll.VerifyWith(ctx, client, res.Directory, res.Path, env.Tenant); err != nil {
		return "", fmt.Errorf("the new key does not work: %w", err)
	}

	cur := plugin.LoadConfig()
	return res.Username, plugin.SaveConfig(reenrolled(cur, res.Directory, res.Path, env.Tenant, cur.StatefsAI))
}

// checkAgent refuses what parley itself can see is wrong.
func checkAgent(env plugin.Env, name, capsFlag string) ([]string, error) {
	if err := personProfile(env, "agent create"); err != nil {
		return nil, err
	}

	// The agent's profile gets the agent's name.
	if err := checkAgentName(name); err != nil {
		return nil, fmt.Errorf("agent create: %w. Choose another name", err)
	}

	return checkCaps("agent create", capsFlag)
}

// checkCaps reads --caps.
func checkCaps(what, capsFlag string) ([]string, error) {
	caps := slices.DeleteFunc(splitCaps(capsFlag), func(c string) bool { return c == "" })
	if len(caps) == 0 {
		return nil, errors.New(what + ": --caps is empty; give some of read,write,own")
	}

	for _, c := range caps {
		if !slices.Contains(agentCaps, c) {
			return nil, fmt.Errorf("%s: an agent cannot hold %q; --caps takes read, write and own", what, c)
		}
	}

	return caps, nil
}

// refusedError is the directory's no to this person. parley does not know the
// rule for who may make agents: the directory has it.
type refusedError struct {
	reason string // the directory's own words
	advice string
	full   bool // the person has as many agents as the organization permits
}

func (e *refusedError) Error() string {
	return "the directory refused (" + e.reason + "). " + e.advice
}

// agentRefusal is the directory's no, and what to do about it.
func agentRefusal(env plugin.Env, err error) error {
	var de *plugin.DirectoryError
	switch {
	case errors.Is(err, plugin.ErrNoAccounts):
		return &refusedError{reason: "it makes no agents from a person's sign-in", advice: askForURL}
	case errors.As(err, &de) && de.Code == "sponsor_seat_limit" && (de.Limit == nil || *de.Limit > 0):
		reason := de.Message
		if de.Limit != nil {
			reason = fmt.Sprintf("the limit in %s is %d agents for each member, and you have reached it", env.Tenant, *de.Limit)
		}

		return &refusedError{full: true, reason: reason, advice: fmt.Sprintf("See your agents, and end one that you do not need: %s agent list. Or ask an administrator for a higher limit", parleyCmd(env))}
	case errors.As(err, &de) && (de.Code == "sponsor_seat_limit" || de.Code == "identity_provider_session" || de.Status == 403):
		return &refusedError{reason: de.Message, advice: "This organization may not let its members make agents yet. " + askForURL}
	}

	return err
}

const askForURL = "Ask an administrator for an enrollment URL, then: parley profile create <name> --auth keypair, and parley --profile <name> enroll '<url>'"

// cleanUpTime is how long the work after a failure may take. It goes on when
// the person pressed Ctrl+C, so nothing that works is left behind.
const cleanUpTime = 15 * time.Second

// endInvitation makes the invitation useless. When that fails, it ends by
// itself a few minutes later.
func endInvitation(ctx context.Context, env plugin.Env, inv plugin.AgentInvitation) {
	if inv.ID == "" {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanUpTime)
	defer cancel()
	_ = plugin.RevokeAgentInvitation(ctx, env, inv.ID)
}

// undoAgent takes back what agentCreate made: the invitation, the seat and the
// profile. The directory may have made the agent although its answer did not
// arrive, so parley looks. What cannot be undone is named.
func undoAgent(ctx context.Context, env plugin.Env, name string, inv plugin.AgentInvitation, err error) error {
	endInvitation(ctx, env, inv)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanUpTime)
	defer cancel()
	said := asideProfile(env, name)
	agents, lerr := plugin.Agents(ctx, env)
	if lerr != nil || inv.ID == "" {
		return fmt.Errorf("%w\n%s parley could not see if the directory made the agent. Look with: parley --profile %s agent list", err, said, env.Profile.Name)
	}

	i := slices.IndexFunc(agents, func(a plugin.AgentSeat) bool { return a.InvitedBy == inv.ID })
	if i < 0 {
		return fmt.Errorf("%w\n%s No agent was made. You can run the command again", err, said)
	}

	agent := agents[i].Username
	if _, eerr := plugin.EndAgent(ctx, env, agent); eerr != nil {
		return fmt.Errorf("%w\n%s The directory made the agent %s, and parley could not remove it: %v. Remove it: parley --profile %s agent remove %s", err, said, agent, eerr, env.Profile.Name, agent)
	}

	return fmt.Errorf("%w\n%s The agent %s is removed again. You can run the command again", err, said, agent)
}

// asideProfile puts the profile of an agent that is undone aside, and says so.
// This process acts with the person's profile again.
func asideProfile(env plugin.Env, name string) string {
	if !plugin.SignedInOnce(env) { // CreateAgentOnce puts its own back
		plugin.SetProfileFlag(env.Profile.Name)
	}
	if _, err := profile.Remove(name, time.Now()); err != nil {
		return fmt.Sprintf("The new profile %s stays: %v.", name, err)
	}

	return "The new profile is put aside."
}

// agentList shows the agents that are tied to the person, or every agent.
func agentList(ctx context.Context, env plugin.Env, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("agent list", flag.ContinueOnError)
	all := fs.Bool("all", false, "every agent of the organization, not only yours")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if fs.NArg() > 0 {
		return fmt.Errorf("agent list: unexpected %q", fs.Arg(0))
	}

	if err := agentPerson(env, "agent list"); err != nil {
		return err
	}

	agents, err := plugin.Agents(ctx, env)
	if err != nil {
		return fmt.Errorf("agent list: %w", err)
	}

	if !*all {
		me := plugin.MyClaims(ctx, env).Sub
		agents = slices.DeleteFunc(agents, func(a plugin.AgentSeat) bool { return me == "" || a.Sponsor != me })
	}

	if len(agents) == 0 {
		fmt.Fprintf(out, "no agents in %s%s\n", env.Tenant, map[bool]string{false: " are yours (--all shows every one)"}[*all])
		return nil
	}

	here := agentProfiles(env.Directory)
	rows := make([][]string, 0, len(agents))
	for _, a := range agents {
		row := []string{a.Username, madeAt(a.CreatedAt), madeText(a.Labels), orNone(here[a.Username])}
		if *all {
			row = append(row, orNone(a.Sponsor))
		}

		rows = append(rows, row)
	}

	head := []string{"AGENT", "MADE", "WHERE", "PROFILE HERE"}
	if *all {
		head = append(head, "TIED TO")
	}

	newPrinter(out).ListTable(head, rows, nil)
	return nil
}

// madeAt is the time, which the directory gives to an admin only.
func madeAt(t time.Time) string {
	if t.IsZero() {
		return orNone("")
	}

	return t.Local().Format("2006-01-02 15:04")
}

// madeText is where an agent was made, in a few words. The table cleans it:
// the labels come from whoever made the agent.
func madeText(labels map[string]string) string {
	var out []string
	for _, k := range []string{"made_on", "made_in", "made_in_session"} {
		if v := labels[k]; v != "" {
			out = append(out, v)
		}
	}

	return orNone(strings.Join(out, " "))
}

// agentProfiles is the profile on this machine that holds each agent's key.
func agentProfiles(directory string) map[string]string {
	out := map[string]string{}
	for _, name := range profile.List() {
		f, paths, err := profile.Load(name)
		if err != nil || f.UsesOIDC() || !plugin.SameDirectory(f.Directory, directory) {
			continue
		}

		if id, err := identityfile.Read(paths.IdentityPath(f)); err == nil {
			out[id.Username] = name
		}
	}

	return out
}

// agentRemove ends an agent: named as the directory names it, or by its
// profile here.
func agentRemove(ctx context.Context, env plugin.Env, args []string, p *prompt, out io.Writer) error {
	name, rest := leadingArg(args)
	fs := flag.NewFlagSet("agent remove", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask")
	if err := fs.Parse(rest); err != nil {
		return err
	}

	if name == "" || fs.NArg() > 0 {
		return errors.New("agent remove needs one agent (parley agent list)")
	}

	if err := agentPerson(env, "agent remove"); err != nil {
		return err
	}

	if err := atTerminal("the end of an agent seat"); err != nil {
		return err
	}

	agents, err := plugin.Agents(ctx, env)
	if err != nil {
		return fmt.Errorf("agent remove: %w", err)
	}

	// The directory's name first: it is the whole name of one agent. Then the
	// name of a profile on this machine.
	here := agentProfiles(env.Directory)
	i := slices.IndexFunc(agents, func(a plugin.AgentSeat) bool { return a.Username == name })
	if i < 0 {
		i = slices.IndexFunc(agents, func(a plugin.AgentSeat) bool { return here[a.Username] == name })
	}

	if i < 0 {
		return fmt.Errorf("agent remove: %s has no agent %s (parley agent list --all)", env.Tenant, name)
	}

	// An admin can end every agent of the organization, so say whose it is.
	agent, whose := agents[i].Username, "tied to nobody"
	if by := agents[i].Sponsor; by != "" {
		whose = "made by " + by
	}

	if !*yes {
		if p == nil {
			return errors.New("agent remove asks first, so it needs a terminal. To go ahead without the question, add --yes")
		}

		if _, err := p.ask("Agent "+plainText(agent)+", "+plainText(whose)+".\nType its name to end it: ", func(s string) error {
			if s != agent {
				return errors.New("that is not the name")
			}

			return nil
		}); err != nil {
			return errors.New("nothing changed")
		}
	}

	ended, err := plugin.EndAgent(ctx, env, agent)
	if err != nil {
		return fmt.Errorf("agent remove: %w", err)
	}

	if ended.SeatStays {
		fmt.Fprintf(out, "the keys of %s (%s) are revoked.\n", plainText(agent), plainText(whose))
		fmt.Fprintln(out, "Its seat stays, because it owns channels. What it already holds works for some minutes, and an agent that works against you can use them to add a key to itself and go on.")
		fmt.Fprintln(out, "Only the end of the seat stops it for sure. For that, an operator of the directory gives its channels another owner; then run this command again.")
	} else {
		fmt.Fprintf(out, "agent %s (%s) is removed\n", agent, whose)
		if n := ended.Namespaces; n > 0 {
			who := "you"
			if by := agents[i].Sponsor; by != plugin.MyClaims(ctx, env).Sub {
				who = plainText(by)
			}

			fmt.Fprintf(out, "It owned %d of the channels and recordings here. They stay, and %s can still open them.\n", n, who)
		}
	}

	if prof := here[agent]; prof != "" {
		fmt.Fprintf(out, "its profile is still on this machine. To put it aside: parley profile remove %s\n", prof)
	}

	return nil
}
