package main

// agentattach.go is `parley agent attach`: a person who is signed in gives
// this machine a key of an agent that is there already, for example one that
// they made on another computer.
//
// The person's sign-in mints one enrollment token for that agent, and the
// enrollment redeems it in the same command. So no key is copied from one
// machine to another: the agent has one key for each machine. The directory
// decides who may (statefs cluster/pkg/api/sponsors.go): an agent that is
// tied to the person, or a seat that has no key yet.
//
// The guards are those of `agent create`: a person at a terminal, and a
// token that is never printed.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

func agentAttach(ctx context.Context, env plugin.Env, args []string, p *prompt, out io.Writer) error {
	name, rest := leadingArg(args)
	fs := flag.NewFlagSet("agent attach", flag.ContinueOnError)
	as := fs.String("as", "", "the name of the profile that holds the key (default: the agent's name)")
	capsFlag := fs.String("caps", "", "what the new key may do: some of read,write,own (default: what the agent's other keys may do)")
	use := fs.Bool("use", false, "make the agent's profile this machine's default")
	if err := fs.Parse(rest); err != nil {
		return err
	}

	if name == "" && fs.NArg() == 1 {
		name = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return fmt.Errorf("agent attach: unexpected %q", fs.Arg(0))
	}

	if err := agentPerson(env, "agent attach"); err != nil {
		return err
	}

	if err := atTerminal("a new key for an agent"); err != nil {
		return err
	}

	agents, err := plugin.Agents(ctx, env)
	if err != nil {
		return fmt.Errorf("agent attach: %w", err)
	}

	here := agentProfiles(env.Directory)
	agent, err := whichAgent(agents, here, plugin.MyClaims(ctx, env).Sub, name, env, p)
	if err != nil {
		return err
	}

	// This machine has a key of it: one is enough.
	if prof := here[agent]; prof != "" {
		if *as != "" && *as != prof {
			return fmt.Errorf("agent attach: this machine has a key of %s already, in profile %s. Use that one: parley profile use %s", agent, prof, prof)
		}

		if err := keyWorks(ctx, env, prof); err != nil {
			return fmt.Errorf("agent attach: this machine has a key of %s in profile %s, and it does not work: %w\nWhen the directory refused the key, put it aside and run this again: parley profile remove %s", agent, prof, err, prof)
		}

		fmt.Fprintf(out, "this machine has a key of %s already, in profile %s\n", agent, prof)
		return useAgent(prof, *use, out)
	}

	prof := *as
	if prof == "" {
		prof = agent
	}

	if err := profile.ValidName(prof); err != nil {
		return fmt.Errorf("agent attach: %w. Give one with --as", err)
	}

	if prof == profile.Legacy || profileTaken(prof) {
		return fmt.Errorf("agent attach: this machine already has a profile %s (%s). Give another name with --as", prof, filepath.Dir(profile.PathsFor(prof).Config))
	}

	keys, kerr := plugin.AgentKeys(ctx, env, agent)
	caps, err := attachCaps(agent, *capsFlag, keys, kerr)
	if err != nil {
		return err
	}

	if kerr == nil && len(keys) == 0 {
		fmt.Fprintf(out, "%s has no key at this time. The new one may %s\n", agent, strings.Join(caps, ", "))
	}

	token, err := plugin.AgentKeyToken(ctx, env, agent, caps)
	if err != nil {
		return attachRefusal(agent, err)
	}

	if err := agentProfile(env, prof); err != nil {
		endKeyToken(ctx, env, token)
		return err
	}

	if err := enrollInto(ctx, env, prof, caps, token); err != nil {
		return fmt.Errorf("%w%s", notAttached(ctx, env, agent, prof, token, err), strayKey(ctx, env, agent, prof, keys, kerr))
	}

	if err := useAgent(prof, *use, out); err != nil {
		return err
	}

	fmt.Fprintf(out, "this machine now has its own key of %s (%s). The keys on other machines still work\n", agent, strings.Join(caps, ","))
	return nil
}

// whichAgent is the agent that was named, as the directory names it or by its
// profile here. With no name the person chooses one of their own.
func whichAgent(agents []plugin.AgentSeat, here map[string]string, me, name string, env plugin.Env, p *prompt) (string, error) {
	if name != "" {
		i := slices.IndexFunc(agents, func(a plugin.AgentSeat) bool { return a.Username == name })
		if i < 0 {
			i = slices.IndexFunc(agents, func(a plugin.AgentSeat) bool { return here[a.Username] == name })
		}

		if i < 0 {
			return "", fmt.Errorf("agent attach: %s has no agent %s (parley agent list). To make one: parley agent create <name>", env.Tenant, name)
		}

		// A seat that is tied to nobody can be a new one: the directory decides.
		if by := agents[i].Sponsor; by != "" && by != me {
			return "", fmt.Errorf("agent attach: %s is tied to %s, so only they can give it a key. To make one of your own: parley agent create <name>", agents[i].Username, by)
		}

		return agents[i].Username, nil
	}

	mine := slices.DeleteFunc(agents, func(a plugin.AgentSeat) bool { return me == "" || a.Sponsor != me })
	if len(mine) == 0 {
		return "", fmt.Errorf("agent attach: you have no agents in %s yet. To make one: parley agent create <name>", env.Tenant)
	}

	if p == nil {
		return "", errors.New("agent attach needs the name of an agent (parley agent list)")
	}

	choices := make([]choice, 0, len(mine))
	for _, a := range mine {
		label := a.Username + ", made " + madeAt(a.CreatedAt)
		if on := a.Labels["made_on"]; on != "" {
			label += " on " + plainText(on)
		}

		if prof := here[a.Username]; prof != "" {
			label += " (this machine has its key, in profile " + prof + ")"
		}

		choices = append(choices, choice{Label: label})
	}

	i, err := p.choose("Which agent do the sessions on this machine act as?", choices)
	if err != nil {
		return "", err
	}

	return mine[i].Username, nil
}

// plainText drops what could draw on the terminal: the labels come from
// whoever made the agent.
func plainText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || (r >= 0x7f && r < 0xa0) {
			return -1
		}

		return r
	}, s)
}

// attachCaps is --caps, or what the agent's other keys may do: an agent that
// may only read does not get more on a new machine because nobody said so.
// When the keys differ, it is what every one of them may do.
func attachCaps(agent, capsFlag string, keys []plugin.AgentKey, err error) ([]string, error) {
	if capsFlag != "" {
		return checkCaps("agent attach", capsFlag)
	}

	if err != nil {
		return nil, fmt.Errorf("agent attach: parley cannot see what %s may do, so say it with --caps: %w", agent, err)
	}

	caps := slices.DeleteFunc(slices.Clone(agentCaps), func(c string) bool {
		return slices.ContainsFunc(keys, func(k plugin.AgentKey) bool { return !slices.Contains(k.Caps, c) })
	})
	if len(caps) == 0 {
		return nil, fmt.Errorf("agent attach: the keys of %s have none of read, write and own in common. Say what the new one may do with --caps", agent)
	}

	return caps, nil
}

// attachRefusal is the directory's no, and what to do about it.
func attachRefusal(agent string, err error) error {
	var de *plugin.DirectoryError
	switch {
	case errors.Is(err, plugin.ErrNoAccounts):
		return fmt.Errorf("agent attach: this directory cannot do this from a person's sign-in. %s", askForURL)
	case errors.As(err, &de) && (de.Code == "identity_provider_session" || de.Status == 403):
		return fmt.Errorf("agent attach: the directory refused %s (%s). You can attach an agent that you made with your sign-in, in an organization that you are an admin of. %s", agent, de.Message, askForURL)
	}

	return fmt.Errorf("agent attach: %w", err)
}

// endKeyToken makes the token useless. When that fails, it ends by itself
// 15 minutes later.
func endKeyToken(ctx context.Context, env plugin.Env, token string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanUpTime)
	defer cancel()
	_ = plugin.EndAgentKeyToken(ctx, env, token)
}

// notAttached ends the token, and puts the new profile aside when it holds no
// key.
func notAttached(ctx context.Context, env plugin.Env, agent, prof, token string, err error) error {
	endKeyToken(ctx, env, token)
	if holdsKey(prof, agent) {
		return fmt.Errorf("agent attach: this machine has its key of %s, in profile %s, but the check after it failed: %w\nTry: parley --profile %s whoami", agent, prof, err, prof)
	}

	said := "The empty profile is put aside. You can run the command again"
	if _, rerr := profile.Remove(prof, time.Now()); rerr != nil {
		said = fmt.Sprintf("The empty profile %s stays: %v", prof, rerr)
	}

	return fmt.Errorf("agent attach: %w\n%s", err, said)
}

// holdsKey says whether the profile has a key of this agent.
func holdsKey(prof, agent string) bool {
	id, err := identityfile.Read(profile.PathsFor(prof).IdentityPath(profile.File{}))
	return err == nil && id.Username == agent
}

// keyWorks asks the directory for a token with the key in a profile.
func keyWorks(ctx context.Context, env plugin.Env, prof string) error {
	f, paths, err := profile.Load(prof)
	if err != nil {
		return err
	}

	_, err = enroll.VerifyWith(ctx, env.HTTPClient(30*time.Second), env.Directory, paths.IdentityPath(f), f.Tenant)
	return err
}

// strayKey says when the directory took the new key although this machine does
// not hold it: its answer was lost.
func strayKey(ctx context.Context, env plugin.Env, agent, prof string, before []plugin.AgentKey, err error) string {
	if holdsKey(prof, agent) {
		return ""
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanUpTime)
	defer cancel()
	now, nerr := plugin.AgentKeys(ctx, env, agent)
	if err != nil || nerr != nil {
		return ". parley could not see if the directory kept a key that no machine holds"
	}

	for _, k := range now {
		if !slices.ContainsFunc(before, func(b plugin.AgentKey) bool { return b.ID == k.ID }) {
			return ". " + agent + " has one more key at the directory now (" + k.ID + "), and this machine does not hold it. An admin can end it in the console"
		}
	}

	return ""
}
