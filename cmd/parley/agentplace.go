package main

// agentplace.go is where `parley agent create` and `parley agent attach` put
// the agent to use: the machine's default (--use), one project (--project) or
// one agent session (--session). The last two leave the default as it is.
//
// With --session a new seat is for that session only, so the directory ends
// the seat when it was not used for sessionSeatIdle.

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/scope"
)

// sessionSeatIdle is how long a seat made for one session lives without use.
// A session can be resumed after a weekend. The directory stops the agents of
// a person who stays away after the same time.
const sessionSeatIdle = 7 * 24 * time.Hour

// agentPlace is where the agent's profile is used.
type agentPlace struct {
	use, project, session bool
	sessionID             string
	dir                   string // the project: see profile.PinDir
}

func (a *agentPlace) flags(fs *flag.FlagSet) {
	fs.BoolVar(&a.use, "use", false, "make the agent's profile this machine's default")
	fs.BoolVar(&a.project, "project", false, "use the agent in this project only ("+profile.ProjectFile+" at the root of the git repository, or here)")
	fs.BoolVar(&a.session, "session", false, "use the agent in one agent session only")
	fs.StringVar(&a.sessionID, "session-id", "", "the agent session for --session")
}

// check reads the flags once they are parsed, before anything is made.
func (a *agentPlace) check(what string) error {
	a.session = a.session || a.sessionID != ""
	if (a.use && a.project) || (a.use && a.session) || (a.project && a.session) {
		return fmt.Errorf("%s: give one of --use, --project and --session", what)
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	a.dir = profile.PinDir(cwd)

	if !a.session {
		return nil
	}

	if a.sessionID == "" {
		a.sessionID = plugin.HostSessionFromEnv()
	}

	if a.sessionID == "" {
		return fmt.Errorf("%s: say which agent session, with --session-id. Run the same command in that session: it cannot make the agent, and it prints the whole command for you to copy", what)
	}

	if profile.SessionPinPath(a.sessionID) == "" {
		return fmt.Errorf("%s: %q is not a session id", what, a.sessionID)
	}

	return nil
}

// idle is how long a new seat lives without use; 0 is for ever.
func (a agentPlace) idle() time.Duration {
	if a.session {
		return sessionSeatIdle
	}

	return 0
}

// forPerson adds the whole command to the refusal that an agent session gets,
// so the person can copy it and need not look for the session's id.
func (a agentPlace) forPerson(refused error, env plugin.Env, what string, args []string) error {
	if plugin.AgentHost() == "" || (!a.project && !a.session) {
		return refused
	}

	words := []string{"cd", plugin.ShellQuote(a.dir), "&&", parleyCmd(env), what}
	named := false
	for _, arg := range args {
		named = named || strings.HasPrefix(strings.TrimLeft(arg, "-"), "session-id")
		words = append(words, plugin.ShellQuote(arg))
	}

	if a.session && !named {
		words = append(words, "--session-id", plugin.ShellQuote(a.sessionID))
	}

	return fmt.Errorf("%w:\n  %s", refused, strings.Join(words, " "))
}

// put makes the profile the one in use there. It is one write, so nothing has
// changed when it fails.
func (a agentPlace) put(name string) error {
	switch {
	case a.use:
		return profile.UseDefault(name)
	case a.project:
		if err := profile.PinProject(a.dir, name); err != nil {
			return err
		}

		// Another person who gets the file has no profile with that name.
		if err := scope.ExcludeFromGit(profile.ProjectRoot(a.dir), profile.ProjectFile); err != nil {
			fmt.Fprintf(os.Stderr, "note: git still sees %s (%v). Do not commit it: another person has no profile with that name\n", profile.ProjectFile, err)
		}

		return nil
	case a.session:
		return profile.PinSession(a.sessionID, name)
	}

	return nil
}

func (a agentPlace) putAndSay(name string, out io.Writer) error {
	if err := a.put(name); err != nil {
		return err
	}

	a.say(name, out)
	return nil
}

// say tells where the agent is used now, or how to use it.
func (a agentPlace) say(name string, out io.Writer) {
	switch {
	case a.use:
		fmt.Fprintf(out, "%s is now the machine default\n", name)
	case a.project:
		fmt.Fprintf(out, "it is used in %s (%s). The machine default is as it was\n", a.dir, profile.ProjectFile)
	case a.session:
		fmt.Fprintf(out, "it is used in the session %s. The machine default is as it was\n", a.sessionID)
	default:
		fmt.Fprintf(out, "to let the agents on this machine act as it: parley profile use %s (--project or --session: only there)\n", name)
		return
	}

	if by := strings.TrimSpace(os.Getenv("PARLEY_PROFILE")); by != "" && by != name {
		fmt.Fprintf(out, "note: PARLEY_PROFILE is %s in this shell, and it wins over this choice\n", by)
	}
}
