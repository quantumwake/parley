package plugin

// carry.go — a session keeps its seat when its profile changes.
//
// Problem: a pin file (`.parley-profile`) or `parley profile use` makes the
// same session id act for another profile. Everything a session keeps lives
// under the profile's data directory, so the new profile saw a stranger:
// not armed (no wake), no handle (posts showed the account name), and the
// machine's channels instead of the session's own.
//
// Decision: at session start, when the same session id has state under
// another profile on this machine, and none (or older state) under the
// current one, carry three things over and say so:
//
//   - armed: only when the session was not disarmed in either profile
//     (the user's `disarm` always wins);
//   - the handle, when the current profile's session has none, or only a
//     default made from the folder name (defaulthandle.go);
//   - the followed channels the current identity can read, by namespace
//     id. A channel it cannot read is never joined, and never named.
//
// Nothing else crosses: no credential, token, identity file, delegation,
// spool or recording. Only the three kinds of state above are read.
//
// Cursor: a carried channel is the same namespace (same id), so its log and
// its positions are the same. The old cursor is exactly "this session has
// read up to here": starting there loses no post and repeats none. The
// head is not used, because it would skip posts that came while the
// session was away. Only a cursor that is past the head (a damaged file) is
// set to the head.
//
// Once: the first run writes a "carried" note in the session's directory.
// Later starts do nothing, so a channel the user leaves, or a `disarm`, is
// never undone. The one exception is a channel that could not be checked
// (the directory did not answer): its id is kept in the note and tried at
// later starts for a day (carryRetryEvery, carryGiveUpAfter).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/store"
)

// carryCheckBudget bounds the directory reads one carry makes.
const carryCheckBudget = 4 * time.Second

// carryNote is the record of one carry. It holds ids and counts, never the
// name of a channel.
type carryNote struct {
	From        string   `json:"from"`
	To          string   `json:"to"`
	Armed       bool     `json:"armed,omitempty"`
	Handle      string   `json:"handle,omitempty"`
	Channels    int      `json:"channels,omitempty"`
	NotReadable int      `json:"not_readable,omitempty"`
	OverCap     int      `json:"over_cap,omitempty"`
	Elsewhere   bool     `json:"elsewhere,omitempty"` // the old profile is another installation: no channels
	Retry       []string `json:"retry,omitempty"`     // ids that could not be checked yet
	GaveUp      int      `json:"gave_up,omitempty"`   // ids never checked in carryGiveUpAfter
	Followed    []string `json:"followed,omitempty"`  // ids this carry followed
	Disarmed    bool     `json:"disarmed,omitempty"`  // the old profile's newer disarm was applied
	Left        int      `json:"left,omitempty"`      // leaves from the old profile applied
	Began       int64    `json:"began_ms"`
	LastTryMs   int64    `json:"last_try_ms,omitempty"`
	Done        bool     `json:"done"` // every step ran; false means stopped half way
	Told        bool     `json:"told"` // the agent has been told
}

// carrySource is another profile's data directory, and the directory (the
// statefs installation) that profile talks to. Directory is "" when it is
// not known.
type carrySource struct{ Label, Data, Directory string }

// carrySources lists the other profiles on this machine: the legacy layout
// and every named profile, except the one env acts for. Tests replace it.
var carrySources = func(env Env) []carrySource {
	all := []carrySource{{Label: profile.Legacy, Data: legacyPaths().Data, Directory: legacyDirectory()}}
	for _, name := range profile.List() {
		f, _, err := profile.Load(name)
		if err != nil {
			f.Directory = "" // a profile that cannot be read has no known directory
		}

		all = append(all, carrySource{Label: name, Data: profile.PathsFor(name).Data, Directory: f.Directory})
	}

	self := filepath.Clean(env.DataDir)
	return slices.DeleteFunc(all, func(s carrySource) bool { return filepath.Clean(s.Data) == self })
}

// legacyDirectory is the directory the legacy layout talked to, read from
// the legacy records only. In a named profile LoadConfig answers that
// profile's own config, and STATEFS_DIRECTORY says where this process goes
// now: neither proves where the old profile was.
//
// The proof is the legacy config file, which `parley enroll` writes with the
// directory. When it names none, the enrolled identity file it points at (or
// the default one) records the directory it was enrolled with; an older
// identity file may record none. "" is unknown, and unknown counts as
// another installation.
func legacyDirectory() string {
	var cfg Config
	if b, err := os.ReadFile(legacyConfigPath()); err == nil {
		_ = json.Unmarshal(b, &cfg)
	}

	if d := strings.TrimSpace(cfg.Directory); d != "" {
		return d
	}

	path := cfg.Identity
	if path == "" {
		path = identityfile.DefaultPath()
	}

	f, err := identityfile.Read(path)
	if err != nil {
		return ""
	}

	return strings.TrimSpace(f.Directory)
}

// sameInstallation says two directory URLs name one statefs installation:
// the same scheme, host and port (a default port is the same as none),
// with case and a trailing slash ignored. A missing or unparsable URL is
// never the same: a channel id from one installation means nothing in
// another, so unknown counts as different.
func sameInstallation(a, b string) bool {
	ka, kb := installationKey(a), installationKey(b)
	return ka != "" && ka == kb
}

func installationKey(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.Scheme == "" {
		return ""
	}

	scheme, port := strings.ToLower(u.Scheme), u.Port()
	if port == "" || (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}

	return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port + strings.TrimRight(u.Path, "/")
}

// carryStore builds the store that judges what the current identity can
// read. Tests replace it.
var carryStore = StoreFromEnv

func carriedPath(env Env) string {
	return filepath.Join(sessionsDir(env), env.Session, "carried")
}

func carryLockPath(env Env) string {
	return filepath.Join(sessionsDir(env), env.Session, ".carry.lock")
}

func readCarried(env Env) (carryNote, bool) {
	b, err := os.ReadFile(carriedPath(env))
	if err != nil {
		return carryNote{}, false
	}

	var n carryNote
	return n, json.Unmarshal(b, &n) == nil
}

// safeSessionID says id is one plain directory name, so it cannot reach
// out of the sessions directory.
func safeSessionID(id string) bool {
	return id != "" && id != "." && id != ".." && filepath.Base(id) == id && !strings.ContainsAny(id, `/\`)
}

// seatState is what one profile keeps for one session.
type seatState struct {
	armed, disarmed bool
	handle          string
	auto            bool // the handle is a default (defaulthandle.go), not a choice
	subs            []Subscription
	at              time.Time // the newest of the files above
}

func (s seatState) any() bool {
	return s.armed || s.disarmed || s.handle != "" || len(s.subs) > 0
}

// readSeat reads the session's state under env's data directory. A damaged
// or partial file counts as absent.
func readSeat(env Env) seatState {
	s := seatState{
		armed:    markerSet(armedPath(env)),
		disarmed: markerSet(disarmedPath(env)),
		handle:   Participant(env),
		auto:     markerSet(autoHandlePath(env)),
		subs:     Subscriptions(env),
	}

	newest := func(path string) {
		if fi, err := os.Stat(path); err == nil && fi.ModTime().After(s.at) {
			s.at = fi.ModTime()
		}
	}

	newest(armedPath(env))
	newest(disarmedPath(env))
	newest(handleFile(env))
	// A channel left by hand is a decision too, and it is not in subs.
	machine := env
	machine.Session = ""
	for _, sub := range Subscriptions(machine) {
		newest(sessionFile(env, sub.Name))
	}

	return s
}

// carryWanted says env is an agent session that can act at all.
func carryWanted(env Env) bool {
	return env.Refused == nil && safeSessionID(env.Session) && !isViewer(env) && authorOf(env) != ""
}

// newestSource is the other profile with the newest state for this session.
func newestSource(env Env) (carrySource, seatState, bool) {
	var best carrySource
	var bestState seatState
	found := false
	for _, src := range carrySources(env) {
		st := readSeat(Env{DataDir: src.Data, Session: env.Session})
		if !st.any() {
			continue
		}

		if !found || st.at.After(bestState.at) {
			best, bestState, found = src, st, true
		}
	}

	return best, bestState, found
}

// lockCarry takes the session's carry lock, waiting for a carry already
// running (the session start and its rewake hook start together).
func lockCarry(env Env) (unlock func(), ok bool) {
	if err := os.MkdirAll(filepath.Dir(carryLockPath(env)), 0o700); err != nil {
		return nil, false
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		f, err := tryLock(carryLockPath(env))
		if err == nil {
			return func() { f.Close() }, true
		}

		if !errors.Is(err, errLocked) {
			return func() {}, true // no lock on this file system: go on without
		}

		if time.Now().After(deadline) {
			return nil, false
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// carryNow is the clock of the carry. Tests replace it.
var carryNow = time.Now

// carryStop is called after each step of a carry; a test answers true to
// stop the carry there, as a killed process would. Production never stops.
var carryStop = func(step string) bool { return false }

// carryRetryEvery is the least time between two checks of channels the
// directory did not answer for. The session start, every Stop and the
// rewake hook all call the carry, so a count of calls would be used up in
// two turns; time is not.
const carryRetryEvery = 5 * time.Minute

// carryGiveUpAfter is when an unchecked channel is given up on. A short
// outage must not lose a channel for good, and neither must a long sleep:
// the check runs first, and only one that fails after this time is the last.
const carryGiveUpAfter = 24 * time.Hour

// carryDue says a note still asks for work: the carry was stopped half way,
// or channels wait for a check and the next check is due.
func carryDue(n carryNote) bool {
	if !n.Done {
		return true
	}

	since := carryNow().UnixMilli() - n.LastTryMs
	return len(n.Retry) > 0 && (since < 0 || since >= carryRetryEvery.Milliseconds()) // < 0: the clock was ahead
}

// saveNote writes the note. It is written before each step it describes,
// so a carry that is stopped is finished at the next start, not forgotten.
func saveNote(env Env, note carryNote) bool {
	if err := writeJSONFile(carriedPath(env), note); err != nil {
		logLine(env, "profile-carry", err.Error())
		return false
	}

	return true
}

// carryProfileState does the carry described at the top of this file. It
// never fails a hook. The note is written first and marked done last, and
// every step can run twice, so a carry that was stopped in between is
// finished at the next start.
func carryProfileState(ctx context.Context, env Env) {
	if !carryWanted(env) {
		return
	}

	// The common start: already carried, nothing to do. One file read.
	if n, ok := readCarried(env); ok && !carryDue(n) {
		return
	}

	unlock, ok := lockCarry(env)
	if !ok {
		return
	}

	defer unlock()
	note, had := readCarried(env)
	if had && !carryDue(note) {
		return // the other process carried while this one waited
	}

	var (
		src   carrySource
		from  seatState
		found bool
	)
	if had {
		src, from, found = sourceNamed(env, note.From)
	} else {
		src, from, found = newestSource(env)
	}

	if !found {
		if had { // the other profile is gone: what was carried stays
			note.Done, note.Retry = true, nil
			saveNote(env, note)
		}

		return
	}

	if !had {
		to := readSeat(env)
		if to.any() && !from.at.After(to.at) {
			return // the session has newer state here: nothing is stale
		}

		note = carryNote{From: src.Label, To: env.Profile.Label(), Began: carryNow().UnixMilli()}
		if !saveNote(env, note) || carryStop("note") {
			return
		}
	}

	mode := carryFirst
	switch {
	case had && !note.Done:
		mode = carryResume
	case had:
		mode = carryRetry
	}

	if !carryOnce(ctx, env, src, from, &note, mode) {
		return
	}

	note.Done, note.LastTryMs = true, carryNow().UnixMilli()
	note.Told = !note.worthSaying()
	if !saveNote(env, note) {
		return
	}

	logLine(env, "profile-carry", fmt.Sprintf("from profile %s: armed=%v handle=%v channels=%d not readable=%d over limit=%d unchecked=%d",
		note.From, note.Armed, note.Handle != "", note.Channels, note.NotReadable, note.OverCap, len(note.Retry)))
}

// worthSaying says the note has something to tell the agent.
func (n carryNote) worthSaying() bool {
	return n.Armed || n.Disarmed || n.Handle != "" || n.Channels > 0 || n.Left > 0 || n.Elsewhere ||
		n.NotReadable > 0 || n.OverCap > 0 || n.GaveUp > 0 || len(n.Retry) > 0
}

// carryMode is how much of the carry a run does.
type carryMode int

const (
	carryFirst  carryMode = iota // a new carry
	carryResume                  // a carry that was stopped: every step again
	carryRetry                   // only the channels that could not be checked
)

// sourceNamed finds the profile a note says the state came from.
func sourceNamed(env Env, label string) (carrySource, seatState, bool) {
	for _, src := range carrySources(env) {
		if src.Label != label {
			continue
		}

		st := readSeat(Env{DataDir: src.Data, Session: env.Session})
		return src, st, st.any()
	}

	return carrySource{}, seatState{}, false
}

// modTime is when path last changed; the zero time when it is not there.
func modTime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}

	return fi.ModTime()
}

// carryOnce moves the state, and answers false when it was stopped.
func carryOnce(ctx context.Context, env Env, src carrySource, from seatState, note *carryNote, mode carryMode) bool {
	srcEnv := Env{DataDir: src.Data, Session: env.Session}
	if mode != carryRetry {
		if !carryArmed(env, srcEnv, from, note) || !carryHandle(env, from, note) {
			return false
		}
	}

	// A channel id means something only in the installation that made it.
	// Another installation is never asked about an id of this one.
	if !sameInstallation(src.Directory, env.Directory) {
		note.Elsewhere = len(from.subs) > 0
		return true
	}

	if mode != carryRetry {
		carryLeaves(env, srcEnv, note)
	}

	return carryChannels(ctx, env, from, note, mode)
}

// carryArmed carries the armed marker. The user's last decision wins: a
// disarm in the new profile always blocks it, and a disarm in the old one
// that is newer than this profile's armed marker is applied here.
func carryArmed(env, srcEnv Env, from seatState, note *carryNote) bool {
	if from.disarmed && markerSet(armedPath(env)) && modTime(disarmedPath(srcEnv)).After(modTime(armedPath(env))) {
		note.Disarmed = true
		if !saveNote(env, *note) {
			return true
		}

		if err := removeMarker(armedPath(env)); err != nil {
			logLine(env, "profile-carry", "disarm: "+err.Error())
		}

		if err := writeMarker(disarmedPath(env)); err != nil {
			logLine(env, "profile-carry", "disarm: "+err.Error())
		}

		return !carryStop("armed")
	}

	if !from.armed || from.disarmed || markerSet(disarmedPath(env)) {
		note.Armed = false
		return true
	}

	if markerSet(armedPath(env)) && !note.Armed {
		return true // armed here by the session itself: not ours to claim
	}

	note.Armed = true
	if !saveNote(env, *note) {
		return true
	}

	if !markerSet(armedPath(env)) {
		if err := writeMarker(armedPath(env)); err != nil {
			logLine(env, "profile-carry", "arm: "+err.Error())
			note.Armed = false
		}
	}

	return !carryStop("armed")
}

// carryHandle carries the session's chosen handle. A default made from the
// folder is not a choice and does not travel; a handle the new session
// chose is never replaced.
func carryHandle(env Env, from seatState, note *carryNote) bool {
	if from.handle == "" || from.auto {
		return true
	}

	have := Participant(env)
	if have == from.handle && note.Handle == from.handle {
		return true // done by an earlier run
	}

	if have != "" && !markerSet(autoHandlePath(env)) && have != note.Handle {
		note.Handle = ""
		return true
	}

	// A name given to one channel with `join --as` is a choice too.
	for _, sub := range Subscriptions(env) {
		if sub.Participant != "" && sub.Participant != note.Handle {
			note.Handle = ""
			return true
		}
	}

	note.Handle = from.handle
	if !saveNote(env, *note) {
		return true
	}

	if _, err := SetParticipant(env, from.handle); err != nil {
		logLine(env, "profile-carry", "handle: "+err.Error())
		note.Handle = ""
		return true
	}

	return !carryStop("handle")
}

// carryLeaves applies a leave the user made in the old profile after this
// profile last touched the channel: the user's last decision wins.
func carryLeaves(env, srcEnv Env, note *carryNote) {
	machine := srcEnv
	machine.Session = ""
	for _, s := range Subscriptions(machine) {
		st, ok := readSession(srcEnv, s.Name)
		if !ok || st.Joined {
			continue
		}

		for _, d := range Subscriptions(env) {
			if d.ID != s.ID || !modTime(sessionFile(srcEnv, s.Name)).After(modTime(sessionFile(env, d.Name))) {
				continue
			}

			cur, ok := readSession(env, d.Name)
			if !ok {
				continue
			}

			cur.Joined = false
			if err := writeJSONFile(sessionFile(env, d.Name), cur); err != nil {
				logLine(env, "profile-carry", "leave: "+err.Error())
				continue
			}

			note.Left++
		}
	}
}

// readable is what the directory said about one channel.
type readable int

const (
	readUnknown readable = iota // no answer
	readYes
	readNo
)

// carryChannels carries the followed channels the current identity can
// read. It asks the directory about each id once, all at the same time.
// It answers false when it was stopped.
func carryChannels(ctx context.Context, env Env, from seatState, note *carryNote, mode carryMode) bool {
	want := from.subs
	switch mode {
	case carryRetry:
		want = slices.DeleteFunc(slices.Clone(want), func(s Subscription) bool { return !slices.Contains(note.Retry, s.ID) })
		note.Retry = nil
		if carryNow().UnixMilli()-note.Began > carryGiveUpAfter.Milliseconds() {
			defer func() { note.GaveUp, note.Retry = note.GaveUp+len(note.Retry), nil }()
		}

	default:
		note.NotReadable, note.OverCap, note.Retry = 0, 0, nil
	}

	// What this session follows already, or left by hand, is not touched.
	// After a stopped carry, what it follows of the old list is what that
	// carry followed.
	have := map[string]bool{}
	for _, s := range Subscriptions(env) {
		have[s.ID] = true
	}

	want = slices.DeleteFunc(slices.Clone(want), func(s Subscription) bool {
		if s.ID != "" && have[s.ID] && mode == carryResume && !slices.Contains(note.Followed, s.ID) {
			note.Followed = append(note.Followed, s.ID)
		}

		return s.ID == "" || have[s.ID]
	})
	note.Channels = len(note.Followed)
	if len(want) == 0 {
		return true
	}

	st, err := carryStore(env)
	if err != nil {
		logLine(env, "profile-carry", "store: "+err.Error())
		for _, s := range want {
			note.Retry = append(note.Retry, s.ID)
		}

		return true
	}

	cctx, cancel := context.WithTimeout(ctx, carryCheckBudget)
	defer cancel()
	heads := make([]store.Position, len(want))
	verdict := make([]readable, len(want))
	Parallel(len(want), 8, func(i int) {
		h, err := st.Head(cctx, want[i].ID)
		switch {
		case err == nil:
			heads[i], verdict[i] = h, readYes
		case errors.Is(err, store.ErrRefused), errors.Is(err, store.ErrNotFound):
			verdict[i] = readNo
		}
	})

	machine := env
	machine.Session = ""
	nameOf := map[string]string{}
	for _, s := range Subscriptions(machine) {
		nameOf[s.ID] = s.Name
	}

	for i, s := range want {
		switch verdict[i] {
		case readNo:
			note.NotReadable++
		case readUnknown:
			note.Retry = append(note.Retry, s.ID)
		default:
			carryChannel(env, s, heads[i], nameOf, from.auto, note)
			if saveNote(env, *note) && carryStop("channel") {
				return false
			}
		}
	}

	return true
}

// carryChannel follows one readable channel in this session.
func carryChannel(env Env, s Subscription, head store.Position, nameOf map[string]string, autoHandle bool, note *carryNote) {
	if len(Subscriptions(env)) >= MaxSubscriptions {
		note.OverCap++
		return
	}

	name := carryName(env, s, nameOf)
	if st, ok := readSession(env, name); ok && !st.Joined {
		return // left by hand in this session: it stays left
	}

	cursor := s.Cursor
	if cursor < 0 || cursor > int64(head) {
		cursor = int64(head)
	}

	mode, pick := s.Mode, s.DigestPick
	if mode != "full" && mode != "digest" {
		mode, pick = "full", "all"
	}

	// A default handle (made from the old folder) is not a choice: it is not
	// copied to the channel, so the new profile can make its own.
	as := Participant(env)
	if as == "" && !autoHandle && ValidHandle(s.Participant) == nil {
		as = s.Participant
	}

	joined := s.JoinedMs
	if joined == 0 {
		joined = time.Now().UnixMilli()
	}

	sub := Subscription{Name: name, ID: s.ID, Mode: mode, DigestPick: pick, Cursor: cursor, JoinedMs: joined, Participant: as}
	if err := placeSub(env, sub); err != nil {
		logLine(env, "profile-carry", "follow "+s.ID+": "+err.Error())
		return
	}

	note.Followed = append(note.Followed, s.ID)
	note.Channels = len(note.Followed)
}

// carryName is the name a carried channel is followed under here: the name
// this machine already uses for the id, else the old name when it means no
// other channel here, else the id.
func carryName(env Env, s Subscription, nameOf map[string]string) string {
	name := joinName(env, s.ID, s.Name, nameOf)
	if m, ok := readMachine(env, name); ok && m.ID != s.ID {
		return s.ID
	}

	return name
}

// carryNotice is the line the session start shows once for a carry: what
// was kept and what was not. It names no channel.
func carryNotice(env Env) string {
	if !carryWanted(env) {
		return ""
	}

	if n, ok := readCarried(env); !ok || n.Told || !n.Done {
		return ""
	}

	unlock, ok := lockCarry(env)
	if !ok {
		return ""
	}

	defer unlock()
	n, ok := readCarried(env)
	if !ok || n.Told || !n.Done {
		return ""
	}

	n.Told = true
	if err := writeJSONFile(carriedPath(env), n); err != nil {
		return ""
	}

	return " " + n.text()
}

// text is the carry in plain words.
func (n carryNote) text() string {
	var kept []string
	if n.Armed {
		kept = append(kept, "armed")
	}

	if n.Handle != "" {
		kept = append(kept, "the name "+n.Handle)
	}

	if n.Channels > 0 {
		kept = append(kept, plural(n.Channels, "channel"))
	}

	s := fmt.Sprintf("This session changed profile (%s → %s)", n.From, n.To)
	switch {
	case len(kept) > 0:
		s += ": kept " + listWords(kept) + "."
	case n.Disarmed || n.Left > 0:
		s += "."
	default:
		s += ": kept nothing."
	}

	if n.Disarmed {
		s += " You disarmed it in the other profile, so it is disarmed here."
	}

	if n.Left > 0 {
		s += " You left " + plural(n.Left, "channel") + " in the other profile, so you left here too."
	}

	if n.GaveUp > 0 {
		s += " Not checked within 24 hours, so not followed: " + plural(n.GaveUp, "channel") + "."
	}

	if n.Elsewhere {
		s += " Another installation: channels are not kept."
	}

	if n.NotReadable > 0 {
		s += " Not readable here: " + plural(n.NotReadable, "channel") + "."
	}

	if n.OverCap > 0 {
		s += fmt.Sprintf(" Not followed, the limit is %d: %s.", MaxSubscriptions, plural(n.OverCap, "channel"))
	}

	if len(n.Retry) > 0 {
		s += " Not checked yet, the directory did not answer: " + plural(len(n.Retry), "channel") + "; the next start tries again."
	}

	return s
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}

	return fmt.Sprintf("%d %ss", n, word)
}

// listWords joins items as "a", "a and b", or "a, b, and c".
func listWords(items []string) string {
	switch len(items) {
	case 0:
		return "nothing"
	case 1:
		return items[0]
	case 2:
		return items[0] + " and " + items[1]
	}

	return strings.Join(items[:len(items)-1], ", ") + ", and " + items[len(items)-1]
}
