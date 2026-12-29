package bg

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// MaxAgents is how many background agents run at once on a machine.
const MaxAgents = 3

var (
	// ErrRuns: another parley has this agent.
	ErrRuns = errors.New("bg: the agent runs already")
	// ErrFull: MaxAgents run.
	ErrFull = fmt.Errorf("bg: %d background agents run already, which is the limit", MaxAgents)

	errLocked = errors.New("locked")
)

// agentName is a name that is also a folder and a branch.
var agentName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Home is the folder of all background agents of this machine.
type Home string

// Agent is the folder of one agent.
type Agent struct {
	Name string
	Dir  string
}

// Agent is the folder of the agent name, which need not be there.
func (h Home) Agent(name string) (Agent, error) {
	if !agentName.MatchString(name) {
		return Agent{}, fmt.Errorf("bg: %q is not a name for an agent: use a-z, 0-9 and -, at most 32", name)
	}

	return Agent{Name: name, Dir: filepath.Join(string(h), "agents", name)}, nil
}

// Agents are those that have a folder, by name.
func (h Home) Agents() ([]Agent, error) {
	entries, err := os.ReadDir(filepath.Join(string(h), "agents"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	var all []Agent
	for _, e := range entries {
		if a, err := h.Agent(e.Name()); err == nil && e.IsDir() {
			all = append(all, a)
		}
	}

	return all, nil
}

// Plan is what a person asked for. Record, Inbox and Outbox are the files of the runner. State is the folder of
// the driver. Work is where the agent works when it has a worktree of its own.
func (a Agent) Record() File  { return File(filepath.Join(a.Dir, "record.json")) }
func (a Agent) Inbox() File   { return File(filepath.Join(a.Dir, "inbox.json")) }
func (a Agent) Outbox() File  { return File(filepath.Join(a.Dir, "outbox.json")) }
func (a Agent) Plan() File    { return File(filepath.Join(a.Dir, "plan.json")) }
func (a Agent) PID() File     { return File(filepath.Join(a.Dir, "pid.json")) }
func (a Agent) Log() string   { return filepath.Join(a.Dir, "log") }
func (a Agent) State() string { return filepath.Join(a.Dir, "state") }
func (a Agent) Work() string  { return filepath.Join(a.Dir, "work") }

// Claim takes the agent and one of the places on this machine, until release.
// The system gives both back when this process ends, however it ends.
func (h Home) Claim(a Agent) (release func(), err error) {
	if err := os.MkdirAll(a.Dir, 0o700); err != nil {
		return nil, err
	}

	own, err := lockFile(filepath.Join(a.Dir, "lock"))
	for range 20 { // Runs has it for a moment
		if !errors.Is(err, errLocked) {
			break
		}

		time.Sleep(10 * time.Millisecond)
		own, err = lockFile(filepath.Join(a.Dir, "lock"))
	}

	if errors.Is(err, errLocked) {
		return nil, fmt.Errorf("%w: %s", ErrRuns, a.Name)
	}

	if err != nil {
		return nil, err
	}

	for i := range MaxAgents {
		place, err := lockFile(filepath.Join(string(h), fmt.Sprintf("place-%d", i+1)))
		if err == nil {
			return func() { _, _ = place.Close(), own.Close() }, nil
		}

		if !errors.Is(err, errLocked) {
			return nil, errors.Join(err, own.Close())
		}
	}

	return nil, errors.Join(ErrFull, own.Close())
}

// Runs says whether a runner has the agent now.
func (a Agent) Runs() bool {
	if _, err := os.Stat(filepath.Join(a.Dir, "lock")); err != nil {
		return false
	}

	f, err := lockFile(filepath.Join(a.Dir, "lock"))
	if err != nil {
		return errors.Is(err, errLocked)
	}

	_ = f.Close()
	return false
}

// notPassed are what names a session, an identity or a harness of the shell
// that starts the agent. With them the agent would pass for that session.
var notPassed = []string{
	"PARLEY_", "CLAUDE_CODE_", "CLAUDECODE", "CLAUDE_PLUGIN_", "CLAUDE_PROJECT_DIR", "GROK_SESSION_ID", "CODEX_THREAD_ID",
	"CURSOR_CONVERSATION_ID", "KAS_SESSION_ID", "ANTIGRAVITY_",
}

// passed are the names of notPassed that an agent does need.
var passed = []string{"PARLEY_HOME", "PARLEY_PROFILE", "PARLEY_FEATURES", "CLAUDE_CODE_OAUTH_TOKEN"}

// Environ is environ for an agent.
func Environ(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return !slices.Contains(passed, name) &&
			slices.ContainsFunc(notPassed, func(p string) bool { return strings.HasPrefix(name, p) })
	})
}
