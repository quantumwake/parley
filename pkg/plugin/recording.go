package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/event"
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

// Recording is one session's switch as stored.
type Recording struct {
	// OffSinceMs is when it was turned off; 0 while recording.
	OffSinceMs int64 `json:"off_since_ms,omitempty"`
	// Off are the periods it was off and was turned back on, [from, to).
	Off [][2]int64 `json:"off,omitempty"`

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
	ms := now.UnixMilli()
	switch {
	case on && r.OffSinceMs != 0:
		r.Off = append(r.Off, [2]int64{r.OffSinceMs, ms})
		r.OffSinceMs = 0
	case !on && r.OffSinceMs == 0:
		r.OffSinceMs = ms
	default:
		return false, nil
	}

	return true, writeJSONFile(path, r)
}

// recordingWatch answers offAt for a long-lived process (the daemon),
// reading the switch again only when its file changes.
type recordingWatch struct {
	path  string
	mu    sync.Mutex
	mtime time.Time
	size  int64
	rec   Recording
}

func watchRecording(env Env) *recordingWatch {
	return &recordingWatch{path: recordingPath(env)}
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

	return w.rec.offAt(ts)
}
