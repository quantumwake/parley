package main

// accountsguide.go — the guide of this machine: `parley login` and `parley
// setup` with no flags on a terminal, `parley accounts guide [action]`, and
// the ACCOUNTS tab of `parley tui` (w).
//
// Problem: `parley setup` said "This machine already uses the profile X. 1)
// Keep it 2) Set up another one" to a person with many profiles, keys and
// names, and showed one of them. Nothing showed the hierarchy: which profiles
// there are, the keys of each, which live session acts as which key, the
// roster, and that all of it is local to this machine except each profile's
// directory.
//
// Decision: a person at a terminal first sees this machine as one tree
// (pkg/tui/machine.go, the same as `parley accounts`) and three actions: set
// up parley here (on a machine with no profile) or sign in; who your agents
// act as (a new agent, one you have, your own account, an enrollment link);
// sign out. `parley login` and `parley setup` show the same menu. The names
// of the sessions show in the tree by themselves; the roster is a command
// for the few who reserve a name. Each action is the guide that was there
// already, asked with the arrow keys (pkg/tui/choose.go): the same functions
// as `parley login`, `parley setup`, `parley agent attach --link` and
// `parley roster`, never a second copy of their rules. Then the tree comes
// back, read again.
//
// Flags answer the questions for scripts, and keep the path they had: any
// flag of login, --no-tui, a pipe, or an agent host means numbered lines or
// no questions at all.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/tui"
)

// hubHere says that the full-screen guide can open: a person at a terminal
// (arrowsHere), and no profile named by --profile or PARLEY_PROFILE, which
// asks for that profile alone.
func hubHere() bool {
	if !arrowsHere() || atTerminal("the guide") != nil {
		return false
	}

	src := plugin.EnvFromProcess().Profile.Source
	return src != profile.SourceFlag && src != profile.SourceEnv
}

// accountsHub opens the full-screen guide of `parley login` and `parley
// setup`: the same menu for both. It ends when the person quits.
func accountsHub(ctx context.Context) error {
	return tui.RunAccounts(tui.AccountsConfig{
		Load: plugin.Machine,
		Me:   currentSession(),
		Menu: hubMenu,
		Do:   func(id string) error { return accountStep(ctx, id) },
	})
}

// hubMenu is the menu of the guide, with Quit.
func hubMenu(m plugin.MachineView) []tui.Action { return tui.AccountActions(m, true) }

// accountStep is one action of the full-screen guide, with the terminal.
//
// Its own ctrl+c: main's ends the process's context for good, and the person
// can still choose another action after one that they stopped. The profile
// that an action chose is forgotten after it: the next one chooses its own.
func accountStep(ctx context.Context, id string) error {
	actx, stop := signal.NotifyContext(context.WithoutCancel(ctx), os.Interrupt)
	defer stop()
	defer plugin.SetProfileFlag("")

	p := promptFromTerminal()
	if p == nil {
		return errors.New("the guide needs a terminal")
	}

	p.path = []string{"This machine"}
	return quietStop(accountAction(actx, id, p, os.Stdout))
}

// quietStop is a "no" or a stop that the guide has said already.
func quietStop(err error) error {
	if errors.Is(err, errSaidNo) {
		return nil
	}

	if errors.Is(err, errInterrupted) {
		return errors.New("stopped. Nothing changed")
	}

	return err
}

// accountsGuide is `parley accounts guide [action]`: the full-screen guide,
// or one action of it (the ACCOUNTS tab of `parley tui` (w) runs those). With --no-tui, or
// where the arrow keys cannot be used, the same in numbered lines.
func accountsGuide(ctx context.Context, args []string) error {
	if i := slices.Index(args, "--no-tui"); i >= 0 {
		tuiOff, args = true, slices.Delete(args, i, i+1)
	}

	if err := atTerminal("parley accounts guide"); err != nil {
		return err
	}

	p := promptFromTerminal()
	if p == nil {
		return errors.New("parley accounts guide asks questions, so it needs a terminal. Without one: parley accounts, and the commands it names")
	}

	p.path = []string{"This machine"}
	switch {
	case len(args) > 1:
		return fmt.Errorf("parley accounts guide [%s]", strings.Join(actionIDs(), "|"))
	case len(args) == 1:
		if !slices.Contains(actionIDs(), args[0]) {
			return fmt.Errorf("parley accounts guide: no action %q (%s)", args[0], strings.Join(actionIDs(), ", "))
		}

		return quietStop(accountAction(ctx, args[0], p, os.Stdout))
	case hubHere():
		return accountsHub(ctx)
	}

	return textHub(ctx, p, os.Stdout)
}

func actionIDs() []string { return tui.ActionIDs() }

// textHub is the full-screen guide in numbered lines: the tree, the actions,
// again until Quit.
func textHub(ctx context.Context, p *prompt, out io.Writer) error {
	for {
		m := plugin.Machine()
		acts := hubMenu(m)
		choices := make([]choice, len(acts))
		for i, a := range acts {
			choices[i] = choice{Label: a.Label, Hint: a.Hint}
		}

		drawMachine(newPrinter(out), out, m, currentSession(), false)
		i, err := p.choose("What do you want to do?", choices)
		if err != nil || acts[i].ID == tui.ActQuit {
			return nil
		}

		if err := quietStop(accountAction(ctx, acts[i].ID, p, out)); err != nil {
			fmt.Fprintln(out, err)
		}

		plugin.SetProfileFlag("")
		p.path = []string{"This machine"}
	}
}

// accountAction runs one action. p asks; its path is the header so far.
func accountAction(ctx context.Context, id string, p *prompt, out io.Writer) error {
	switch id {
	case tui.ActSetup:
		return guidedSetupWith(ctx, p, realSetupActions(), out, false)
	case tui.ActSignIn:
		return guideSignIn(ctx, p, out, seatAnswers{})
	case tui.ActWho:
		return guideWho(ctx, p, out)
	case tui.ActUse:
		return guideUse(ctx, p, out)
	case tui.ActAgentNew:
		return guideAgent(ctx, p, out, signInAgent)
	case tui.ActAgentHave:
		return guideAgent(ctx, p, out, signInAttach)
	case tui.ActLink:
		return agentAttach(ctx, envFor(""), []string{"--link"}, p, out)
	case tui.ActRoster:
		return guideRoster(p, out)
	case tui.ActSignOut:
		return guideSignOut(ctx, p, out)
	}

	return fmt.Errorf("no action %q", id)
}

// profileChoice is a profile in a list: its name, and under it what it is.
func profileChoice(pv plugin.ProfileView) choice {
	what := "agent keys"
	if pv.Auth == profile.AuthOIDC {
		what = "your sign-in"
		if !pv.SignedIn {
			what += ", signed out"
		}
	}

	hint := what + " · " + hostOf(pv.Directory)
	if pv.Tenant != "" {
		hint += " · organization " + pv.Tenant
	}

	if pv.Default {
		hint += " · machine default"
	}

	c := choice{Label: pv.Name, Hint: hint}
	if pv.Err != nil {
		c.Closed = "cannot be read"
	}

	return c
}

// people are the profiles that a person signs in with; signedIn only the ones
// with a sign-in kept here.
func people(m plugin.MachineView, signedIn bool) []plugin.ProfileView {
	var out []plugin.ProfileView
	for _, pv := range m.Profiles {
		if pv.Err == nil && pv.Auth == profile.AuthOIDC && (pv.SignedIn || !signedIn) {
			out = append(out, pv)
		}
	}

	return out
}

// pickProfile asks which of list, the machine default first.
func pickProfile(p *prompt, question string, list []plugin.ProfileView, more ...choice) (int, error) {
	choices := make([]choice, 0, len(list)+len(more))
	for _, pv := range list {
		choices = append(choices, profileChoice(pv))
	}

	return p.choose(question, append(choices, more...))
}

// useProfile makes name this process's profile, and puts it in the header.
func useProfile(p *prompt, name string) plugin.Env {
	p.path = append(p.path, name)
	return envFor(name)
}

// envFor makes name this process's profile, and answers its env. Tests
// replace it: the env names the program that prints a token (Self), and in a
// test that must be a fake, never the test binary.
var envFor = func(name string) plugin.Env {
	plugin.SetProfileFlag(name)
	return plugin.EnvFromProcess()
}

// guideSignIn is Sign in: again to a profile of this machine, or to a new one.
// Then who acts in the agent sessions, and where (seatguide.go).
func guideSignIn(ctx context.Context, p *prompt, out io.Writer, given seatAnswers) error {
	list := people(plugin.Machine(), false)
	if len(list) == 0 {
		return guideNewProfile(ctx, p, out, given)
	}

	i, err := pickProfile(p, "Which profile do you sign in with?", list,
		choice{Label: "A new profile", Hint: "another directory, or another account"})
	if err != nil {
		return err
	}

	if i == len(list) {
		return guideNewProfile(ctx, p, out, given)
	}

	env := useProfile(p, list[i].Name)
	fmt.Fprintf(out, "You sign in at %s, with the profile %s.\n", plainText(env.Directory), env.Profile.Label())
	return loginGuided(ctx, env, []oidcauth.Option{oidcauth.WithPrompt(os.Stderr)}, "", p, out, given)
}

// guideNewProfile asks which statefs and how to sign in there, as `parley
// setup` does, makes the profile and signs in. Then the seat guide.
func guideNewProfile(ctx context.Context, p *prompt, out io.Writer, given seatAnswers) error {
	var plan setupPlan
	if err := plan.askSignIn(p); err != nil {
		return err
	}

	if plan.SignIn == signInLater {
		fmt.Fprintln(out, "Nothing changed. To sign in later: parley login")
		return nil
	}

	name, exists := plan.profile()
	p.path = append(p.path, name)
	if err := plan.signIn(ctx, p, realSetupActions(), name, exists); err != nil {
		return err
	}

	return seatGuide{env: envFor(name), p: p, out: out, given: given}.run(ctx)
}

// guideWho is "Who your agents act as": the four ways in one question, then
// the step of each. The seat guide does not ask who again.
func guideWho(ctx context.Context, p *prompt, out io.Writer) error {
	if len(plugin.Machine().Profiles) == 0 {
		fmt.Fprintln(out, "This machine has no profile yet. Choose Set up parley here first.")
		return nil
	}

	i, err := p.choose("Who acts in your agent sessions?", []choice{
		{Label: "A new agent", Hint: "its own key and name, tied to you. You can end it alone"},
		{Label: "An agent that you have", Hint: "one of your agents acts here"},
		{Label: "Your own account", Hint: "a profile of this machine, for this machine, this project or this session"},
		{Label: "An agent from an enrollment link", Hint: "you paste a link from your directory's admin"},
	})
	if err != nil {
		return err
	}

	p.path = append(p.path, []string{"A new agent", "An agent you have", "Your own account", "Enrollment link"}[i])
	return accountAction(ctx, []string{tui.ActAgentNew, tui.ActAgentHave, tui.ActUse, tui.ActLink}[i], p, out)
}

// guideUse is Use a profile: any profile of this machine, for this machine,
// this project or this terminal session. The seat guide asks where, with the
// profile itself as who acts.
func guideUse(ctx context.Context, p *prompt, out io.Writer) error {
	m := plugin.Machine()
	if len(m.Profiles) == 0 {
		fmt.Fprintln(out, "This machine has no profile yet. Choose Set up parley here first.")
		return nil
	}

	i, err := pickProfile(p, "Which profile?", m.Profiles)
	if err != nil {
		return err
	}

	env := useProfile(p, m.Profiles[i].Name)
	return seatGuide{env: env, p: p, out: out, given: seatAnswers{own: true}}.run(ctx)
}

// guideAgent is Make an agent (way signInAgent) and Use an agent you have
// (signInAttach). Both act with a person's sign-in: one that is kept here, or,
// with none, newAgentWithoutKeptSignIn (agentguide_hook.go).
func guideAgent(ctx context.Context, p *prompt, out io.Writer, way signInWay) error {
	list := people(plugin.Machine(), true)
	if len(list) == 0 {
		return newAgentWithoutKeptSignIn(ctx, p, out, way)
	}

	i := 0
	if len(list) > 1 {
		var err error
		if i, err = pickProfile(p, "Which of your sign-ins made the agent? An agent has a profile of its own here; your sign-in lists the agents it made.", list); err != nil {
			return err
		}
	}

	env, err := signedIn(ctx, useProfile(p, list[i].Name), p, out)
	if err != nil {
		return err
	}

	return seatGuide{env: env, p: p, out: out, given: seatAnswers{way: way}}.run(ctx)
}

// guideRoster adds a name to the roster, or takes one away: `parley roster
// add` and `parley roster remove`, with their checks.
func guideRoster(p *prompt, out io.Writer) error {
	if err := notForAgent("the roster of this machine"); err != nil {
		return err
	}

	m := plugin.Machine()
	if m.RosterErr != nil {
		return m.RosterErr
	}

	var names []string
	if m.HasRoster {
		names = m.Roster.Names()
	}

	remove := choice{Label: "Remove a name", Hint: "sessions here can no longer take it"}
	if len(names) == 0 {
		remove.Closed = "the roster has no names yet"
	}

	i, err := p.choose("What changes in the roster? It is a file on this machine.", []choice{
		{Label: "Add a name", Hint: "a name that sessions here may take, and the key it acts as"},
		remove,
	})
	if err != nil {
		return err
	}

	if i == 1 {
		choices := make([]choice, len(names))
		for j, n := range names {
			choices[j] = choice{Label: n, Hint: "acts as " + strings.Join(m.Roster.Participants[n].Identities, ", ")}
		}

		j, err := p.choose("Which name?", choices)
		if err != nil {
			return err
		}

		return rosterRemove([]string{names[j]})
	}

	var refs []string
	var choices []choice
	for _, pv := range m.Profiles {
		for _, iv := range pv.Identities {
			if pv.Err != nil || slices.Contains(refs, iv.Ref) {
				continue
			}

			refs = append(refs, iv.Ref)
			who := iv.Username
			if who == "" {
				who = "a key of " + pv.Name
			}

			choices = append(choices, choice{Label: iv.Ref, Hint: who + " · " + hostOf(pv.Directory)})
		}
	}

	if len(refs) == 0 {
		fmt.Fprintln(out, "No profile here has a key or a sign-in yet. Choose Set up parley here first.")
		return nil
	}

	name, err := p.ask("The name, such as reviewer: ", plugin.ValidHandle)
	if err != nil {
		return err
	}

	j, err := p.choose("Who does "+name+" act as?", choices)
	if err != nil {
		return err
	}

	return rosterAdd([]string{name, "--identity", refs[j]})
}

// guideSignOut forgets a sign-in kept on this machine: `parley logout` for
// the profile chosen, after a yes.
func guideSignOut(ctx context.Context, p *prompt, out io.Writer) error {
	list := people(plugin.Machine(), true)
	if len(list) == 0 {
		fmt.Fprintln(out, "No sign-in is kept on this machine.")
		return nil
	}

	i, err := pickProfile(p, "Which sign-in does this machine forget?", list)
	if err != nil {
		return err
	}

	env := useProfile(p, list[i].Name)
	if used := agentProfileUsers(env); used != "" {
		fmt.Fprintf(out, "%s uses the profile %s. It cannot act until you sign in again.\n", used, env.Profile.Label())
	}

	no, err := p.choose("Go ahead?", []choice{{Label: "Yes, sign out"}, {Label: "No, change nothing"}})
	if err != nil || no == 1 {
		return errSaidNo
	}

	return logout(ctx, env, out)
}
