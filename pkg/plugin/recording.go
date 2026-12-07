package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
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

// offAt says a row that happened at ms falls in a period the switch was off.
func (r Recording) offAt(ms int64) bool {
	if r.OffSinceMs != 0 && ms >= r.OffSinceMs {
		return true
	}

	for _, p := range r.Off {
		if ms >= p[0] && ms < p[1] {
			return true
		}
	}

	return false
}

// SetRecording turns this session's recording on or off at now. changed
// is false when it already was.
func SetRecording(env Env, on bool, now time.Time) (changed bool, err error) {
	if err := requireSession(env); err != nil {
		return false, err
	}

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

// skip says e happened while this session's recording was off. A row
// whose own time did not parse could be from any time, so it is judged
// off once the session has been off at all: while it is off, by its read
// time; after an off period, by that period.
func (w *recordingWatch) skip(e event.Event) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	st, err := os.Stat(w.path)
	switch {
	case err != nil:
		w.rec, w.mtime, w.size = Recording{}, time.Time{}, 0
	case !st.ModTime().Equal(w.mtime) || st.Size() != w.size:
		w.rec, w.mtime, w.size = readRecording(w.path), st.ModTime(), st.Size()
	}

	if e.TimeGuessed && len(w.rec.Off) > 0 {
		return true
	}

	ts := e.TSMs
	if ts == 0 {
		ts = time.Now().UnixMilli()
	}

	return w.rec.offAt(ts)
}
