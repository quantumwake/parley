package main

// agentplace.go is where a profile is put to use: one project (--project), one
// session (--session) or, as the default, the whole machine (--default, --use).
// The first two leave the default as it is.
//
// A session is the terminal session that the person is at: every agent that is
// started in it later finds the choice. With an id it is one agent session. A
// new seat for a session is for that only, so the directory ends the seat when
// it was not used for sessionSeatIdle.

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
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
	terminal              bool   // sessionID is this terminal session
	dir                   string // the project: see profile.PinDir
}

func (a *agentPlace) flags(fs *flag.FlagSet) {
	fs.BoolVar(&a.use, "default", false, "use the agent for all agents on this machine: its profile becomes the default")
	fs.BoolVar(&a.use, "use", false, "the same as --default")
	fs.BoolVar(&a.project, "project", false, "use the agent in this project only ("+profile.ProjectFile+" at the root of the git repository, or here)")
	fs.Var(sessionFlag{a}, "session", "use the agent in this terminal session only; with an id, in that agent session only")
	fs.StringVar(&a.sessionID, "session-id", "", "the same as --session with an id")
}

// ownSession is the session that this process is in. An agent session is the
// one that its host names: PARLEY_SESSION on one command can name another.
func ownSession() string {
	if plugin.AgentHost() != "" {
		return plugin.AgentSessionFromEnv()
	}

	return plugin.HostSessionFromEnv()
}

// noteOtherSession says that commands here act for another session than the one
// that got the choice.
func noteOtherSession(chosen string) {
	if by := strings.TrimSpace(os.Getenv("PARLEY_SESSION")); by != "" && by != chosen {
		fmt.Printf("note: PARLEY_SESSION is %s in this shell, so commands here act for that session and not for %s\n", by, chosen)
	}
}

// check reads the flags once they are parsed, before anything is made.
func (a *agentPlace) check(what string) error {
	a.session = a.session || a.sessionID != ""
	if (a.use && a.project) || (a.use && a.session) || (a.project && a.session) {
		return fmt.Errorf("%s: give one of --project, --session and --default", what)
	}

	if a.dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}

		a.dir = profile.PinDir(cwd)
	}

	if !a.session {
		return nil
	}

	if a.sessionID == "" {
		a.sessionID = ownSession()
	}

	if id, ok := plugin.ThisTerminal(); a.sessionID == "" && ok {
		a.sessionID, a.terminal = id, true
	}

	if a.sessionID == "" {
		return fmt.Errorf("%s: parley cannot tell which terminal session this is. Say which agent session, with its id. In that session, `parley whoami` shows it", what)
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
	named := slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(strings.TrimLeft(arg, "-"), "session-id") })
	for _, arg := range joinSession(args) {
		words = append(words, plugin.ShellQuote(arg))
		if !named && (arg == "--session" || arg == "-session") {
			words = append(words, plugin.ShellQuote(a.sessionID))
		}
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
	case a.terminal:
		return profile.PinTerminal(a.sessionID, name)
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
		fmt.Fprintf(out, "%s is now the machine default. An agent session that is open now keeps its identity; a new one uses %s\n", name, name)
	case a.project:
		fmt.Fprintf(out, "it is used in %s (%s). The machine default is as it was. An agent session that is open there now keeps its identity; a new one uses %s\n", a.dir, profile.ProjectFile, name)
	case a.terminal:
		fmt.Fprintln(out, "it is used by the agents that you start in this terminal. The machine default is as it was")
	case a.session:
		fmt.Fprintf(out, "it is used in the session %s. The machine default is as it was\n", a.sessionID)
	default:
		fmt.Fprintf(out, "to let the agents on this machine act as it: parley profile use %s (or --project, --session: only there)\n", name)
		return
	}

	if by := strings.TrimSpace(os.Getenv("PARLEY_PROFILE")); by != "" && by != name {
		fmt.Fprintf(out, "note: PARLEY_PROFILE is %s in this shell, and it wins over this choice\n", by)
	}
}
