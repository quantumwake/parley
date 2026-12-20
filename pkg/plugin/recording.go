package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/scope"
)

// Recording is switched per session: `parley record off`
// stops recording this session, in any host, until `parley record on`.
// The listener and presence are left alone; `parley disarm` stops the
// listener. What was recorded before stays.
//
// The switch is kept as time: when it was turned off, and the periods it
// was off. Every row carries the time it happened, so one rule covers
// hook rows, transcript blocks and subagent transcripts, and a resumed
// session whose daemon re-reads its transcript from the start still skips
// what happened while it was off.
//
// A project can keep its sessions from being recorded (`parley record off
// --project`, pkg/scope record.go). Each hook puts that rule into the
// session's switch, so the same rule of time covers it. What the user says in
// the session itself wins: "off" over everything, and "on" over the rule that
// held when they said it.

// Recording is one session's switch as stored.
type Recording struct {
	// OffSinceMs is when it was turned off; 0 while recording.
	OffSinceMs int64 `json:"off_since_ms,omitempty"`
	// Off are the periods it was off and was turned back on, [from, to).
	Off [][2]int64 `json:"off,omitempty"`
	// Rule is the project on the user's list that turned it off, "" when the
	// user did so in the session.
	Rule string `json:"rule,omitempty"`
	// Allowed is the projects whose rule the user overruled in the session, and
	// when. A rule that was made later holds again.
	Allowed map[string]int64 `json:"allowed,omitempty"`

	// The session can act for another profile for a time (recordmove.go).
	// These are not the user's switch. Here says this profile holds the
	// session's recording; AwaySinceMs is when it left, 0 when it did not;
	// Away are the periods it was away, [from, to).
	Here        bool       `json:"here,omitempty"`
	AwaySinceMs int64      `json:"away_since_ms,omitempty"`
	Away        [][2]int64 `json:"away,omitempty"`
}

func recordingPath(env Env) string {
	return filepath.Join(sessionsDir(env), env.Session, "recording.json")
}

func readRecording(path string) Recording {
	var r Recording
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &r)
	}

	return r
}

// SessionRecording is this session's switch.
func SessionRecording(env Env) (Recording, error) {
	if err := requireSession(env); err != nil {
		return Recording{}, err
	}

	return readRecording(recordingPath(env)), nil
}

// Recording says whether the session records now.
func (r Recording) Recording() bool { return r.OffSinceMs == 0 }

// offAt says a row that happened at ms is not this profile's to record: the
// switch was off, or the session acted for another profile.
func (r Recording) offAt(ms int64) bool {
	return inPeriods(ms, r.OffSinceMs, r.Off) || inPeriods(ms, r.AwaySinceMs, r.Away)
}

// inPeriods says ms is in one of the periods, or after since when that is set.
func inPeriods(ms, since int64, periods [][2]int64) bool {
	if since != 0 && ms >= since {
		return true
	}

	return slices.ContainsFunc(periods, func(p [2]int64) bool { return ms >= p[0] && ms < p[1] })
}

// SetRecording turns this session's recording on or off at now. changed
// is false when it already was.
func SetRecording(env Env, on bool, now time.Time) (changed bool, err error) {
	if err := requireSession(env); err != nil {
		return false, err
	}

	// A hook can move the session's recording between profiles in the same
	// file (recordmove.go): read it and write it under the same lock, or the
	// switch would put back what it read before the move.
	unlock, err := lockRecordMove()
	if err != nil {
		return false, err
	}

	defer unlock()
	path := recordingPath(env)
	r := readRecording(path)
	here := scope.RecordRule("").Project
	if on && here == scope.RecordList() {
		return false, fmt.Errorf("parley cannot read %s, so no session is recorded. Correct it or delete it first", here)
	}

	changed = r.turn(on, now.UnixMilli())
	if !changed && r.Rule == "" && here == "" {
		return false, nil
	}

	if on {
		r.allow(r.Rule, now)
		r.allow(here, now)
	} else {
		r.Allowed = nil
	}

	r.Rule = ""
	return changed, writeJSONFile(path, r)
}

func (r *Recording) allow(project string, now time.Time) {
	if project == "" {
		return
	}

	if r.Allowed == nil {
		r.Allowed = map[string]int64{}
	}

	r.Allowed[project] = now.UnixMilli()
}

// turn moves the switch at ms. It answers false when it already was there.
func (r *Recording) turn(on bool, ms int64) bool {
	if on == r.Recording() {
		return false
	}

	if on {
		r.Off = append(r.Off, [2]int64{r.OffSinceMs, ms})
		r.OffSinceMs = 0
		return true
	}

	r.OffSinceMs = ms
	return true
}

// rule is the project whose rule keeps this session from being recorded when
// its hook runs in dirs, or "". A rule that turned the recording off holds
// while it is on the user's list, also when the session moves to another
// project: it still holds what it read in the first one.
func (r Recording) rule(dirs []string) string {
	switch {
	case r.OffSinceMs != 0 && r.Rule == "":
		return "" // the user's own "off"
	case r.Rule != "" && scope.StillNotRecorded(r.Rule):
		return r.Rule
	}

	if len(dirs) == 0 {
		dirs = []string{""}
	}

	for _, dir := range dirs {
		if n := scope.RecordRule(dir); n.Project != "" && !r.allows(n) {
			return n.Project
		}
	}

	return ""
}

// allows says that the user overruled n in this session.
func (r Recording) allows(n scope.NotRecorded) bool {
	ms, ok := r.Allowed[n.Project]
	return ok && n.SinceMs <= ms
}

// hookDirs is every folder that a hook names.
func hookDirs(in Input) []string {
	dirs := slices.Clone(in.WorkspaceRoots)
	if in.CWD != "" {
		dirs = append(dirs, in.CWD)
	}

	return dirs
}

// followProjectRecording puts the project's rule for dirs into the session's
// switch. An error means that nobody knows if the session may be recorded.
func followProjectRecording(env Env, dirs []string, now time.Time) error {
	path := recordingPath(env)
	r, err := loadRecording(path)
	if err != nil || r.rule(dirs) == r.Rule {
		return err
	}

	unlock, err := lockRecordMove()
	if err != nil {
		return err
	}

	defer unlock()
	if r, err = loadRecording(path); err != nil {
		return err
	}

	return r.putRule(env, dirs, now)
}

// putRule writes the project's rule for dirs into the switch r, which was read
// under the lock (lockRecordMove).
func (r Recording) putRule(env Env, dirs []string, now time.Time) error {
	rule, ms := r.rule(dirs), now.UnixMilli()
	if rule == r.Rule {
		return nil // a hook beside this one did it
	}

	if rule != "" {
		ms = r.offFrom(env, rule, ms)
	}

	r.turn(rule == "", ms)
	r.Rule = rule
	return writeJSONFile(recordingPath(env), r)
}

// offFrom is when a project's rule, found by a hook at now, starts to hold for
// the session: when the user made it, and not before the last row that the
// session recorded. So what the agent wrote between the rule and this hook stays
// out for good, and the work in another project before this one stays in.
func (r Recording) offFrom(env Env, project string, now int64) int64 {
	last := lastRowMs(env)
	if last == 0 && len(r.Off) == 0 {
		// Nothing of the session was recorded here yet: leave out all of it, also
		// the lines that its transcript got just before this first hook.
		return 1
	}

	for _, p := range r.Off {
		last = max(last, p[1]-1) // at p[1] it was on again
	}

	since := scope.RecordSince(project)
	if since == 0 {
		return now
	}

	return min(now, max(since, last+1))
}

// RecordingIn is the session's switch as its next hook in dir finds it.
func RecordingIn(env Env, dir string) (Recording, error) {
	r, err := SessionRecording(env)
	if err != nil {
		return r, err
	}

	if rule := r.rule([]string{dir}); rule != r.Rule {
		ms := time.Now().UnixMilli()
		if rule != "" {
			ms = r.offFrom(env, rule, ms)
		}

		r.turn(rule == "", ms)
		r.Rule = rule
	}

	return r, nil
}

// SetProjectRecording puts dir's project on the user's list of projects that
// are not recorded, or takes it off. An agent session that asks follows at
// once, also when it overruled the list before; every other one does at its
// next hook.
func SetProjectRecording(env Env, dir string, on bool, now time.Time) (projects []string, changed bool, err error) {
	unlock, err := lockRecordMove()
	if err != nil {
		return nil, false, err
	}

	defer unlock()
	projects, changed, err = scope.SetProjectRecord(dir, on, now)
	if err != nil || agentSession(env) == "" {
		return projects, changed, err
	}

	r, err := loadRecording(recordingPath(env))
	if err != nil {
		return projects, changed, err
	}

	if !on {
		r.Allowed = nil
	}

	return projects, changed, r.putRule(env, []string{dir}, now)
}

// WhyOff says in a few words what turned the recording off.
func (r Recording) WhyOff() string {
	if r.Rule != "" {
		if r.Rule == scope.RecordList() {
			return "parley cannot read " + r.Rule
		}

		return "`parley record off --project` in " + r.Rule
	}

	return "`parley record off` in this session"
}

// recordingWatch answers offAt for a long-lived process (the daemon),
// reading the switch again only when its file changes.
type recordingWatch struct {
	path  string
	dir   string // where the session started
	mu    sync.Mutex
	mtime time.Time
	size  int64
	rec   Recording
}

func watchRecording(env Env, dir string) *recordingWatch {
	return &recordingWatch{path: recordingPath(env), dir: dir}
}

// load reads the switch when its file changed. Call with w.mu held.
func (w *recordingWatch) load() {
	st, err := os.Stat(w.path)
	switch {
	case err != nil:
		w.rec, w.mtime, w.size = Recording{}, time.Time{}, 0
	case !st.ModTime().Equal(w.mtime) || st.Size() != w.size:
		w.rec, w.mtime, w.size = readRecording(w.path), st.ModTime(), st.Size()
	}
}

// awaySince is when the session left this profile, 0 while it is here.
func (w *recordingWatch) awaySince() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.load()
	return w.rec.AwaySinceMs
}

// skip says e happened while this session's recording was off, or while it
// acted for another profile. A row
// whose own time did not parse could be from any time, so it is judged
// off once the session has been off at all: while it is off, by its read
// time; after an off period, by that period.
func (w *recordingWatch) skip(e event.Event) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.load()
	if e.TimeGuessed && len(w.rec.Off)+len(w.rec.Away) > 0 {
		return true
	}

	ts := e.TSMs
	if ts == 0 {
		ts = time.Now().UnixMilli()
	}

	return w.rec.offAt(ts) || w.ruledAt(ts)
}

// ruledAt says the project where the session started was on the user's list at
// ts. The switch says so only from the session's next hook on, and what the
// agent writes before that hook must stay out too.
func (w *recordingWatch) ruledAt(ts int64) bool {
	if w.dir == "" {
		return false
	}

	n := scope.RecordRule(w.dir)
	return n.Project != "" && ts >= n.SinceMs && !w.rec.allows(n)
}
