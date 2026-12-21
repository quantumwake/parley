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
	"path/filepath"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// sessionSeatIdle is how long a seat made for one session lives without use.
// A session can be resumed after a weekend. The directory stops the agents of
// a person who stays away after the same time.
const sessionSeatIdle = 7 * 24 * time.Hour

// agentPlace is where the agent's profile is used.
type agentPlace struct {
	use, project, session bool
	sessionID             string
	dir                   string // the directory the command runs in
}

func (a *agentPlace) flags(fs *flag.FlagSet) {
	fs.BoolVar(&a.use, "use", false, "make the agent's profile this machine's default")
	fs.BoolVar(&a.project, "project", false, "use the agent in this directory only ("+profile.ProjectFile+")")
	fs.BoolVar(&a.session, "session", false, "use the agent in one agent session only")
	fs.StringVar(&a.sessionID, "session-id", "", "the agent session for --session")
}

// check reads the flags once they are parsed, before anything is made.
func (a *agentPlace) check(what string) error {
	a.session = a.session || a.sessionID != ""
	if (a.use && a.project) || (a.use && a.session) || (a.project && a.session) {
		return fmt.Errorf("%s: give one of --use, --project and --session", what)
	}

	var err error
	if a.dir, err = os.Getwd(); err != nil {
		return err
	}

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

// put makes the agent's profile the one in use there, or says how. It is one
// write, so nothing has changed when it fails.
func (a agentPlace) put(name string, out io.Writer) error {
	switch {
	case a.use:
		if err := profile.UseDefault(name); err != nil {
			return err
		}

		fmt.Fprintf(out, "%s is now the machine default\n", name)
	case a.project:
		if err := profile.PinProject(a.dir, name); err != nil {
			return err
		}

		fmt.Fprintf(out, "the agents in %s act as it (%s). The machine default is as it was\n", a.dir, filepath.Join(a.dir, profile.ProjectFile))
	case a.session:
		if err := profile.PinSession(a.sessionID, name); err != nil {
			return err
		}

		fmt.Fprintf(out, "the session %s acts as it. The machine default is as it was\n", a.sessionID)
	default:
		fmt.Fprintf(out, "to let the agents on this machine act as it: parley profile use %s (--project or --session: only there)\n", name)
		return nil
	}

	if by := strings.TrimSpace(os.Getenv("PARLEY_PROFILE")); by != "" && by != name {
		fmt.Fprintf(out, "note: PARLEY_PROFILE is %s in this shell, and it wins over this choice\n", by)
	}

	return nil
}
