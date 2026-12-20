package scope

// record.go is a project's recording rule: parley stays on there, and its
// sessions are not recorded (`parley record off --project`).
//
// It is a file of its own, .parley-record, found by the same walk as
// .parley-scope. With no file a session is recorded. A file that does not say
// "on" counts as off, for the same reason as a project rule.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/quantumwake/parley/pkg/profile"
)

// RecordFile is the recording rule's file name.
const RecordFile = ".parley-record"

// RecordRule is the recording rule for dir: the file that says off, or "" when
// sessions there are recorded.
func RecordRule(dir string) (off string) {
	if dir == "" {
		dir, _ = os.Getwd()
	}

	if dir == "" {
		return ""
	}

	path, ok := profile.ProjectFileFor(dir, RecordFile)
	if !ok || RecordRuleOn(path) {
		return ""
	}

	return path
}

// RecordRuleOn says whether a rule file lets sessions be recorded: it says on,
// or it is gone.
func RecordRuleOn(path string) bool {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return true
	}

	return fromFile(path, SourceProject).On
}

// SetProjectRecord sets the recording rule of dir's project, at its root. On
// removes the rule; it writes "on" only when another rule, of the main
// checkout, would still say off.
func SetProjectRecord(dir string, on bool) (path string, changed bool, err error) {
	path = filepath.Join(profile.ProjectRoot(dir), RecordFile)
	if !on {
		return setRule(path, false, 0o644)
	}

	before := RecordRule(dir)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return path, false, err
	}

	if RecordRule(filepath.Dir(path)) != "" {
		if _, _, err := setRule(path, true, 0o644); err != nil {
			return path, false, err
		}
	}

	return path, before != "", nil
}
