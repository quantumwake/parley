package plugin

// sessionscope.go is parley on or off for one agent session, whatever its
// project or the machine says (`parley scope on|off --session`).
//
// The rule itself is pkg/scope's. The recording switch moves with it:
//
//   - On, where parley was off: nothing from before this moment is
//     recorded. A capture daemon reads a transcript from its start, so
//     without this the whole earlier conversation would be recorded, and
//     the user asked for parley from now on.
//   - Off: a capture daemon that already runs stops recording too. The
//     hooks alone would leave it running until the session ends.

import (
	"time"

	"github.com/quantumwake/parley/pkg/scope"
)

// SetSessionScope turns parley on or off for env's session from now on. cwd
// is the directory whose rule applied until now.
func SetSessionScope(env Env, cwd string, on bool, now time.Time) (changed bool, err error) {
	if err := requireRuleSession(env); err != nil {
		return false, err
	}

	wasOn := scope.For(env.Session, cwd).On
	if err := recordFrom(env, on, wasOn, now); err != nil {
		return false, err
	}

	// The rule last: if the switch above failed, parley stays as it was.
	_, changed, err = scope.SetSession(env.Session, on)
	return changed, err
}

// ClearSessionScope removes the session's rule, so its project or the
// machine decides again. It answers false when there was none.
func ClearSessionScope(env Env, cwd string, now time.Time) (removed bool, err error) {
	if err := requireRuleSession(env); err != nil {
		return false, err
	}

	before := scope.For(env.Session, cwd)
	if before.Source != scope.SourceSession {
		return false, nil
	}

	if err := recordFrom(env, scope.At(cwd).On, before.On, now); err != nil {
		return false, err
	}

	if _, err := scope.ClearSession(env.Session); err != nil {
		return false, err
	}

	return true, forgetChoice(env, cwd, now)
}

// forgetChoice lets the project's recording rule decide for the session again.
func forgetChoice(env Env, cwd string, now time.Time) error {
	unlock, err := lockRecordMove()
	if err != nil {
		return err
	}

	defer unlock()
	path := recordingPath(env)
	r, err := loadRecording(path)
	if err != nil || !r.Recording() {
		return err // parley is off here: the recording stays off too
	}

	r.Allowed, r.AllowedMs = "", 0
	if err := writeJSONFile(path, r); err != nil {
		return err
	}

	return r.putRule(env, []string{cwd}, now)
}

// requireRuleSession refuses a session that cannot have a rule, before
// anything is written for it.
func requireRuleSession(env Env) error {
	if err := requireSession(env); err != nil {
		return err
	}

	if scope.SessionPath(env.Session) == "" {
		return scope.ErrNoSession
	}

	return nil
}

// recordFrom sets the session's recording switch for parley turning on or
// off at now. Turning on where parley was off leaves out everything before
// now.
func recordFrom(env Env, on, wasOn bool, now time.Time) error {
	if on && !wasOn {
		if err := skipBefore(env, now); err != nil {
			return err
		}
	}

	_, err := SetRecording(env, on, now)
	return err
}

// skipBefore marks everything in the session before now as not recorded.
// What parley already recorded stays.
func skipBefore(env Env, now time.Time) error {
	unlock, err := lockRecordMove()
	if err != nil {
		return err
	}

	defer unlock()
	path := recordingPath(env)
	r, err := loadRecording(path)
	if err != nil {
		return err
	}

	r.Off = joinPeriods(append(r.Off, [2]int64{0, now.UnixMilli()}))
	return writeJSONFile(path, r)
}
