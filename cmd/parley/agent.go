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
// another process, and it ends by itself after a few minutes.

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

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

const agentUsage = "usage: parley agent create <name> [--caps read,write,own] [--use]"

// agentCaps is what an agent may hold at most. Never manage: an agent makes
// no agents.
var agentCaps = []string{"read", "write", "own"}

// enrollAgent redeems the invitation in the new profile. Tests replace it.
var enrollAgent = cmdEnroll

func cmdAgent(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "create" {
		return errors.New(agentUsage)
	}

	return agentCreate(ctx, plugin.EnvFromProcess(), args[1:], os.Stdout)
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

	person, _, err := profile.Load(env.Profile.Name)
	if err != nil {
		return err
	}

	token, err := plugin.InviteAgent(ctx, env, name, caps)
	if err != nil {
		return agentRefusal(err)
	}

	// The agent talks to the same directory over the same network rules.
	// statefs.ai and the environment override are the person's own choices,
	// so they are not copied.
	err = profile.Create(profile.File{
		Version: profile.Version, Name: name, Edition: person.Edition,
		Directory: env.Directory, Tenant: env.Tenant, Network: person.Network,
		Auth: profile.Auth{Kind: profile.AuthKeypair},
	})
	if err != nil {
		return err
	}

	plugin.SetProfileFlag(name)
	if err := enrollAgent(ctx, []string{"--directory", env.Directory, "--tenant", env.Tenant, "--caps", strings.Join(caps, ","), token}); err != nil {
		return agentNotEnrolled(name, err)
	}

	if *use {
		if err := profile.UseDefault(name); err != nil {
			return err
		}

		fmt.Fprintf(out, "%s is now the machine default\n", name)
	} else {
		fmt.Fprintf(out, "to let the agents on this machine act as it: parley profile use %s\n", name)
	}

	fmt.Fprintln(out, "it sees the channels it makes, and the ones you give it: parley grant <channel> --user <the agent's name above> --access read,write")
	fmt.Fprintf(out, "the agent is tied to you: if you leave %s it ends, and if you do not sign in for some time it stops until you do (parley login --profile %s)\n", env.Tenant, env.Profile.Name)
	return nil
}

// checkAgent refuses what parley itself can see is wrong.
func checkAgent(env plugin.Env, name, capsFlag string) ([]string, error) {
	if env.Refused != nil {
		return nil, env.Refused
	}

	if !plugin.UsesOIDC(env) {
		return nil, fmt.Errorf("agent create: profile %s signs in with a key. Only a person can make an agent: use a profile that signs in with `parley login` (parley --profile <name> agent create ...)", env.Profile.Label())
	}

	// A seat with a key outlives the session that made it, so an agent does
	// not make one on its own, also where it already acts as the person.
	if host := plugin.AgentHost(); host != "" && !plugin.AsPerson() {
		return nil, fmt.Errorf("%w: this is an agent session (%s), and a new agent seat is a person's decision. Run it in your own terminal, or add --as-person if the person asked for it", plugin.ErrActAsRefused, host)
	}

	if env.Tenant == "" {
		return nil, fmt.Errorf("agent create: this profile uses no organization yet. Make one with `parley org create \"<its name>\"`, or choose one with `parley org use <slug>`. Then: parley --profile %s agent create %s", env.Profile.Name, name)
	}

	// The agent's profile gets the agent's name.
	if err := checkAgentName(name); err != nil {
		return nil, fmt.Errorf("agent create: %w. Choose another name", err)
	}

	caps := slices.DeleteFunc(splitCaps(capsFlag), func(c string) bool { return c == "" })
	if len(caps) == 0 {
		return nil, errors.New("agent create: --caps is empty; give some of read,write,own")
	}

	for _, c := range caps {
		if !slices.Contains(agentCaps, c) {
			return nil, fmt.Errorf("agent create: an agent cannot hold %q; --caps takes read, write and own", c)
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

// agentNotEnrolled puts the new profile aside when it holds no key. When the
// key is there, the agent exists and only the check after it failed.
func agentNotEnrolled(name string, err error) error {
	if _, serr := os.Stat(profile.PathsFor(name).IdentityPath(profile.File{})); serr == nil {
		return fmt.Errorf("agent create: the agent has its key, in profile %s, but the check after it failed: %w\nTry: parley --profile %s whoami", name, err, name)
	}

	if _, rerr := profile.Remove(name, time.Now()); rerr != nil {
		return fmt.Errorf("agent create: %w\nThe empty profile %s stays: %v", err, name, rerr)
	}

	return fmt.Errorf("agent create: %w\nNo agent was made. You can run the command again", err)
}
