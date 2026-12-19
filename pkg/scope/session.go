package scope

// session.go is the rule for one agent session: parley on (or off) in this
// session only, whatever its project or the machine says.

import (
	"errors"
	"io/fs"
	"os"

	"github.com/quantumwake/parley/pkg/profile"
)

// ErrNoSession is a session id that cannot name a rule file.
var ErrNoSession = errors.New("no usable session id")

// SessionPath is ~/.parley/sessions/<session>/scope, or "" for a session id
// that could not be a directory name.
func SessionPath(session string) string { return profile.SessionFile(session, MachineFile) }

// For is the answer for session in dir: the session's own rule, else At(dir).
// An empty session has no rule.
func For(session, dir string) Answer {
	path := SessionPath(session)
	if path == "" {
		return At(dir)
	}

	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return At(dir)
	}

	return fromFile(path, SourceSession)
}

// SetSession writes the session's rule. It answers the file written and
// whether it changed.
func SetSession(session string, on bool) (path string, changed bool, err error) {
	path = SessionPath(session)
	if path == "" {
		return "", false, ErrNoSession
	}

	return setRule(path, on, 0o600)
}

// ClearSession removes the session's rule, so the project or the machine
// decides again. It answers the file removed, or "" when there was none.
func ClearSession(session string) (string, error) {
	path := SessionPath(session)
	if path == "" {
		return "", ErrNoSession
	}

	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}

	return path, err
}
