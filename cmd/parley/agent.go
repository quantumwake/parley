package main

// agent.go is `parley agent create`: a person who is signed in gives an
// agent a seat of its own, with its own key, and needs nobody to send an
// enrollment URL.
//
// Problem: an agent either acted with the person's whole account, or needed
// an enrollment URL that an admin made in the console. For a person who is
// the admin of their own organization that is a detour through a web page.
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

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/procsession"
	"github.com/quantumwake/parley/pkg/profile"
)

const agentUsage = `usage: parley agent create <name> [--caps read,write,own] [--use]
       parley agent attach [<agent>] [--as <profile>] [--caps read,write,own] [--use]
       parley agent list [--all]
       parley agent remove <agent> [--yes]`

// agentCaps is what an agent may hold at most. Never manage: an agent makes
// no agents.
var agentCaps = []string{"read", "write", "own"}

// enrollAgent redeems the invitation in the new profile. Tests replace it.
var enrollAgent = cmdEnroll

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
		env, err := orgForAgent(ctx, env, p, out)
		if err != nil {
			return err
		}

		return agentCreate(ctx, env, args[1:], out)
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

// agentPerson refuses a profile that cannot look after agents.
func agentPerson(env plugin.Env, what string) error {
	if env.Refused != nil {
		return env.Refused
	}

	if !plugin.UsesOIDC(env) {
		return fmt.Errorf("%s: profile %s signs in with a key. Only a person has agents: use a profile that signs in with `parley login` (parley --profile <name> %s ...)", what, env.Profile.Label(), what)
	}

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

	return plugin.EnvFromProcess(), nil
}

// agentCreate makes the seat, and a profile on this machine that holds its
// key. Everything that can be refused here is refused before the directory
// is asked, and the directory is asked before a file is written.
func agentCreate(ctx context.Context, env plugin.Env, args []string, out io.Writer) error {
	name, rest := leadingArg(args)
	fs := flag.NewFlagSet("agent create", flag.ContinueOnError)
	capsFlag := fs.String("caps", strings.Join(agentCaps, ","), "what the agent may do: some of read,write,own (own: make channels)")
	use := fs.Bool("use", false, "make the agent's profile this machine's default")
	if err := fs.Parse(rest); err != nil {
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

	caps, err := checkAgent(env, name, *capsFlag)
	if err != nil {
		return err
	}

	inv, err := plugin.InviteAgent(ctx, env, name, caps, madeWhere())
	if err != nil {
		return agentRefusal(err)
	}

	if err := agentProfile(env, name); err != nil {
		endInvitation(ctx, env, inv)
		return err
	}

	if err := enrollInto(ctx, env, name, caps, inv.Token); err != nil {
		return agentNotEnrolled(ctx, env, name, inv, err)
	}

	if err := useAgent(name, *use, out); err != nil {
		return err
	}

	fmt.Fprintln(out, "it sees the channels it makes, and the ones you give it: parley grant <channel> --user <the agent's name above> --access read,write")
	fmt.Fprintf(out, "the agent is tied to you: it ends when you leave %s, and it stops when parley has not used your sign-in (profile %s) for some time\n", env.Tenant, env.Profile.Name)
	fmt.Fprintf(out, "to see your agents: parley --profile %s agent list\nto end one:         parley --profile %s agent remove <agent>\n", env.Profile.Name, env.Profile.Name)
	return nil
}

// agentProfile makes the profile for an agent's key. The agent talks to the
// same directory over the same network rules. statefs.ai and the environment
// override are the person's own choices, so they are not copied.
func agentProfile(env plugin.Env, name string) error {
	person, _, err := profile.Load(env.Profile.Name)
	if err != nil {
		return err
	}

	return profile.Create(profile.File{
		Version: profile.Version, Name: name, Edition: person.Edition,
		Directory: env.Directory, Tenant: env.Tenant, Network: person.Network,
		Auth: profile.Auth{Kind: profile.AuthKeypair},
	})
}

// enrollInto makes the key in the profile. From here on, this process acts
// with that profile.
func enrollInto(ctx context.Context, env plugin.Env, name string, caps []string, token string) error {
	plugin.SetProfileFlag(name)
	return enrollAgent(ctx, []string{"--directory", env.Directory, "--tenant", env.Tenant, "--caps", strings.Join(caps, ","), token})
}

// useAgent makes the agent's profile the machine's default, or says how.
func useAgent(name string, use bool, out io.Writer) error {
	if !use {
		fmt.Fprintf(out, "to let the agents on this machine act as it: parley profile use %s\n", name)
		return nil
	}

	if err := profile.UseDefault(name); err != nil {
		return err
	}

	fmt.Fprintf(out, "%s is now the machine default\n", name)
	return nil
}

// checkAgent refuses what parley itself can see is wrong.
func checkAgent(env plugin.Env, name, capsFlag string) ([]string, error) {
	if err := agentPerson(env, "agent create"); err != nil {
		return nil, err
	}

	if err := atTerminal("a new agent seat"); err != nil {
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

// agentRefusal is the directory's no, and what to do about it.
func agentRefusal(err error) error {
	var de *plugin.DirectoryError
	switch {
	case errors.Is(err, plugin.ErrNoAccounts):
		return fmt.Errorf("agent create: this directory cannot make agents from a person's sign-in. %s", askForURL)
	case errors.As(err, &de) && (de.Code == "identity_provider_session" || de.Status == 403):
		return fmt.Errorf("agent create: the directory refused (%s). Your sign-in can make agents only in an organization that you are an admin of, and that was made with `parley org create` or in the console. %s", de.Message, askForURL)
	}

	return fmt.Errorf("agent create: %w", err)
}

const askForURL = "Otherwise ask an admin for an enrollment URL, then: parley profile create <name> --auth keypair, and parley --profile <name> enroll '<url>'"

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

// agentNotEnrolled ends the invitation, puts the new profile aside when it
// holds no key, and says what there is now: the directory may have made the
// agent although its answer did not arrive.
func agentNotEnrolled(ctx context.Context, env plugin.Env, name string, inv plugin.AgentInvitation, err error) error {
	endInvitation(ctx, env, inv)
	if _, serr := os.Stat(profile.PathsFor(name).IdentityPath(profile.File{})); serr == nil {
		return fmt.Errorf("agent create: the agent has its key, in profile %s, but the check after it failed: %w\nTry: parley --profile %s whoami", name, err, name)
	}

	said := "The empty profile is put aside."
	if _, rerr := profile.Remove(name, time.Now()); rerr != nil {
		said = fmt.Sprintf("The empty profile %s stays: %v.", name, rerr)
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanUpTime)
	defer cancel()
	agents, lerr := plugin.Agents(ctx, env)
	i := slices.IndexFunc(agents, func(a plugin.AgentSeat) bool { return inv.ID != "" && a.InvitedBy == inv.ID })
	switch {
	case lerr != nil || inv.ID == "":
		return fmt.Errorf("agent create: %w\n%s parley could not see if the directory made the agent. Look with: parley --profile %s agent list", err, said, env.Profile.Name)
	case i >= 0:
		return fmt.Errorf("agent create: %w\n%s The directory made the agent %s, but nobody has its key. Remove it: parley --profile %s agent remove %s", err, said, agents[i].Username, env.Profile.Name, agents[i].Username)
	}

	return fmt.Errorf("agent create: %w\n%s No agent was made. You can run the command again", err, said)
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

		if _, err := p.ask("Agent "+agent+", "+whose+".\nType its name to end it: ", func(s string) error {
			if s != agent {
				return errors.New("that is not the name")
			}

			return nil
		}); err != nil {
			return errors.New("nothing changed")
		}
	}

	stays, err := plugin.EndAgent(ctx, env, agent)
	if err != nil {
		return fmt.Errorf("agent remove: %w", err)
	}

	if stays {
		fmt.Fprintf(out, "the keys of %s (%s) are revoked.\n", agent, whose)
		fmt.Fprintln(out, "Its seat stays, because it owns channels. What it already holds works for some minutes, and an agent that works against you can use them to add a key to itself and go on.")
		fmt.Fprintln(out, "Only the end of the seat stops it for sure. For that, an operator of the directory gives its channels another owner; then run this command again.")
	} else {
		fmt.Fprintf(out, "agent %s (%s) is removed\n", agent, whose)
	}

	if prof := here[agent]; prof != "" {
		fmt.Fprintf(out, "its profile is still on this machine. To put it aside: parley profile remove %s\n", prof)
	}

	return nil
}
