package plugin

// recordmove.go — one session records into one profile at a time.
//
// Problem: the spool, the capture daemon and the recording switch live
// under a profile's data directory. When a session starts to act for
// another profile (a pin, `parley profile use`, another project), the new
// profile's daemon read the transcript from its start, so it recorded what
// the session had said for the old profile, also while recording was off.
// The old profile's daemon kept running, and recorded what the session said
// for the new one.
//
// Decision: the first hook in a profile takes the session's recording
// over, before it spools its row or starts a daemon, and at one moment:
//
//   - every other profile that knows the session is "away" from then on;
//   - this profile is away until then: from the start when the session is
//     new here, else since the session left;
//   - the user's switch comes along: the latest `record off` or `record on`
//     holds, in whichever profile it was given.
//
// Every row carries its time and is judged by these periods (recording.go),
// so a daemon that still runs, or that reads the transcript from its start,
// records only its own profile's part. The periods are kept apart from the
// user's switch. A daemon whose session is away stops (stopWhenAway).
//
// The periods of the other profiles' files are read too, so a profile that
// lost its own finds them again (held).
//
// The other profiles are written first. If anything here fails, this
// profile does not hold the recording: the hook records nothing, and the
// next hook tries again.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/spool"
)

// movedSource is the source of the session.start row that opens a
// session's log in a profile it changed to.
const movedSource = "profile_change"

// movedText is that row's text. It does not name the other profile: the
// row is read in this one's organization.
const movedText = "This session changed its parley profile. The recording here starts at this moment; the earlier part is not in this log."

// recordMoveWait bounds the wait for another hook's change.
const recordMoveWait = 2 * time.Second

// recordMove is what takeRecording did.
type recordMove struct {
	Moved bool // the recording came here from another profile
	First bool // and the session was never recorded here before
}

// otherDataDirs are the data directories of this machine's other profiles.
// The legacy layout counts as one.
func otherDataDirs(env Env) []string {
	dirs := []string{legacyPaths().Data}
	for _, name := range profile.List() {
		dirs = append(dirs, profile.PathsFor(name).Data)
	}

	self := filepath.Clean(env.DataDir)
	return slices.DeleteFunc(dirs, func(d string) bool { return filepath.Clean(d) == self })
}

// takeRecording makes env's profile the one that records env's session,
// from now on. An error means it does not hold the recording: the caller
// must record nothing.
func takeRecording(env Env, now func() time.Time) (recordMove, error) {
	if env.Session == "" || env.Session == ".." || filepath.Base(env.Session) != env.Session {
		return recordMove{}, nil
	}

	// The common hook: this profile holds the recording. One file read.
	if r, err := loadRecording(recordingPath(env)); err == nil && r.Here {
		return recordMove{}, nil
	}

	others := otherDataDirs(env)
	if len(others) == 0 {
		return recordMove{}, nil
	}

	unlock, err := lockRecordMove()
	if err != nil {
		return recordMove{}, err
	}

	defer unlock()
	own, err := loadRecording(recordingPath(env))
	if err != nil {
		return recordMove{}, err
	}

	if own.Here {
		return recordMove{}, nil // a hook beside this one took it
	}

	at := now().UnixMilli()
	mine := own.Away
	first := firstRowMs(env)
	latest, moved := own, false
	for _, dir := range others {
		other := Env{DataDir: dir, Session: env.Session}
		if !knowsSession(other) {
			continue
		}

		r, err := loadRecording(recordingPath(other))
		if err != nil {
			return recordMove{}, err
		}

		moved = true
		if theirs := firstRowMs(other); first != 0 {
			if theirs != 0 && theirs < first {
				mine = append(mine, [2]int64{0, first})
			}

			// Its periods say when it held the recording, also when it wrote
			// no row then. Without them (a parley from before the periods)
			// only its first row says something: a later one than ours is
			// where its part begins. An earlier one does not say when it
			// left, and the time from this spool's first row on is ours.
			switch {
			case r.Here || r.AwaySinceMs != 0 || len(r.Away) > 0:
				mine = append(mine, r.held(0, at)...)
			case theirs > first:
				mine = append(mine, r.held(theirs, at)...)
			}
		}

		if r.switchedMs() > latest.switchedMs() {
			latest = r
		}

		if r.AwaySinceMs != 0 {
			continue
		}

		r.Here, r.AwaySinceMs = false, at
		if err := writeJSONFile(recordingPath(other), r); err != nil {
			return recordMove{}, fmt.Errorf("stop the recording in the session's other profile: %w", err)
		}
	}

	// The spool says whether the session is new here, not the switch:
	// `parley record off` can be given before the first hook, and the earlier
	// part is still not ours.
	known := first != 0
	switch {
	case own.AwaySinceMs != 0:
		mine = append(mine, [2]int64{own.AwaySinceMs, at})
	case moved && !known:
		mine = append(mine, [2]int64{0, at})
	}

	own.Away, own.AwaySinceMs = joinPeriods(mine), 0
	own.follow(latest)
	own.Here = true
	if err := writeJSONFile(recordingPath(env), own); err != nil {
		return recordMove{}, fmt.Errorf("take over the session's recording: %w", err)
	}

	return recordMove{Moved: moved, First: moved && !known}, nil
}

// firstRowMs is when a profile's spool of the session begins, 0 when it has
// none.
func firstRowMs(env Env) int64 {
	for entry, err := range (spool.Session{Dir: SpoolDir(env), ID: env.Session}).Read(0) {
		if err == nil && entry.Event.TSMs > 0 {
			return entry.Event.TSMs
		}
	}

	return 0
}

// lastRowMs is the time of the latest row in a profile's spool of the session,
// 0 when it has none.
func lastRowMs(env Env) (last int64) {
	for entry, err := range (spool.Session{Dir: SpoolDir(env), ID: env.Session}).Read(0) {
		if err == nil {
			last = max(last, entry.Event.TSMs)
		}
	}

	return last
}

// held is when a profile held the recording: from a time until it left, or
// until now, without the periods it was away. takeRecording adds these to
// its own periods, so that it finds them again when its file lost them: a
// parley from before the periods writes the switch without them, and
// without Here, so the next hook comes past the one file read to the repair.
func (r Recording) held(from, until int64) [][2]int64 {
	if r.AwaySinceMs != 0 {
		until = min(until, r.AwaySinceMs)
	}

	var out [][2]int64
	for _, p := range joinPeriods(r.Away) {
		if p[0] > from {
			out = append(out, [2]int64{from, min(p[0], until)})
		}

		from = max(from, p[1])
	}

	return joinPeriods(append(out, [2]int64{from, until}))
}

// joinPeriods puts periods in order, joins those that touch, and leaves out
// the empty ones.
func joinPeriods(periods [][2]int64) [][2]int64 {
	periods = slices.DeleteFunc(slices.Clone(periods), func(p [2]int64) bool { return p[0] >= p[1] })
	slices.SortFunc(periods, func(a, b [2]int64) int { return cmp.Compare(a[0], b[0]) })
	var out [][2]int64
	for _, p := range periods {
		if n := len(out); n > 0 && p[0] <= out[n-1][1] {
			out[n-1][1] = max(out[n-1][1], p[1])
			continue
		}

		out = append(out, p)
	}

	return out
}

// knowsSession says a profile has recorded the session, or holds a switch
// for it.
func knowsSession(env Env) bool {
	return markerSet(spool.Session{Dir: SpoolDir(env), ID: env.Session}.Path()) || markerSet(recordingPath(env))
}

// loadRecording is readRecording that says when a switch is there and
// cannot be read: nobody knows then whether the user turned it off.
func loadRecording(path string) (Recording, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Recording{}, nil
	}

	if err != nil {
		return Recording{}, err
	}

	var r Recording
	if err := json.Unmarshal(b, &r); err != nil {
		return Recording{}, fmt.Errorf("%s: %w", path, err)
	}

	return r, nil
}

// switchedMs is when the user last turned the switch, 0 when never.
func (r Recording) switchedMs() int64 {
	if r.OffSinceMs != 0 {
		return r.OffSinceMs
	}

	if n := len(r.Off); n > 0 {
		return r.Off[n-1][1]
	}

	return 0
}

// follow puts the user's switch as from has it, when from's is the later.
func (r *Recording) follow(from Recording) {
	if from.switchedMs() <= r.switchedMs() {
		return
	}

	r.Rule, r.Allowed = from.Rule, from.Allowed
	switch {
	case from.OffSinceMs != 0 && r.OffSinceMs == 0:
		r.OffSinceMs = from.OffSinceMs
	case from.OffSinceMs == 0 && r.OffSinceMs != 0:
		r.Off = append(r.Off, [2]int64{r.OffSinceMs, from.switchedMs()})
		r.OffSinceMs = 0
	}
}

// lockRecordMove lets one hook on this machine change the periods at a
// time: two hooks of one session can act for two profiles at once.
func lockRecordMove() (unlock func(), err error) {
	if err := os.MkdirAll(profile.Home(), 0o700); err != nil {
		return nil, err
	}

	deadline := time.Now().Add(recordMoveWait)
	for {
		f, err := tryLock(filepath.Join(profile.Home(), "recording.lock"))
		if err == nil {
			return func() { f.Close() }, nil
		}

		if !errors.Is(err, errLocked) || time.Now().After(deadline) {
			return nil, fmt.Errorf("lock the session's recording: %w", err)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// movedRow opens the session's log in a profile it changed to.
func movedRow(author string, source event.Source, session string, now time.Time) event.Event {
	b, _ := json.Marshal(map[string]string{"source": movedSource, "text": movedText})
	return event.Event{ID: event.NewID(), TSMs: now.UnixMilli(), SessionID: session, Source: source,
		Kind: event.KindSessionStart, Role: event.RoleSystem, Identity: author, Content: b}
}

func recordMoveToldPath(env Env) string {
	return filepath.Join(sessionsDir(env), env.Session, "recording.failed")
}

// recordMoveNotice tells the agent, once, that nothing is recorded because
// takeRecording failed.
func recordMoveNotice(env Env, moveErr error) string {
	if moveErr == nil {
		return ""
	}

	logLine(env, "recording", moveErr.Error())
	if markerSet(recordMoveToldPath(env)) {
		return ""
	}

	_ = writeMarker(recordMoveToldPath(env))
	return " parley: this session is not recorded, because its recording could not be moved to this profile (" + moveErr.Error() + "). Tell the user. The session's earlier profile may still record its answers; a new session records normally."
}

// awayGrace is how long a daemon goes on after its session left the
// profile: the transcript's last lines from before are still read.
var awayGrace = 3 * time.Second

// stopWhenAway cancels ctx once the session acts for another profile and
// everything from before the change is delivered.
func stopWhenAway(ctx context.Context, off *recordingWatch, sp spool.Session) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	grace := awayGrace // read here: the goroutine outlives a test that sets it
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(grace / 3):
			}

			since := off.awaySince()
			if since != 0 && time.Since(time.UnixMilli(since)) >= grace && !unacked(sp) {
				cancel()
				return
			}
		}
	}()

	return ctx, cancel
}
