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
// the next start, up to carryTries times.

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

// carryTries bounds the starts that try an unchecked channel again.
const carryTries = 3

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
	Tries       int      `json:"tries,omitempty"`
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
	for _, sub := range s.subs {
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

// carryProfileState does the carry described at the top of this file. It
// never fails a hook: a problem goes to the log, and nothing is half done
// in a way the next start cannot finish.
func carryProfileState(ctx context.Context, env Env) {
	if !carryWanted(env) {
		return
	}

	// The common start: already carried, nothing to retry. One file read.
	if n, ok := readCarried(env); ok && len(n.Retry) == 0 {
		return
	}

	unlock, ok := lockCarry(env)
	if !ok {
		return
	}

	defer unlock()
	note, had := readCarried(env)
	if had && len(note.Retry) == 0 {
		return // the other process carried while this one waited
	}

	src, from, found := newestSource(env)
	if had {
		src, from, found = sourceNamed(env, note.From)
	}

	if !found {
		return
	}

	to := readSeat(env)
	if !had && to.any() && !from.at.After(to.at) {
		return // the session has newer state here: nothing is stale
	}

	if !had {
		note = carryNote{From: src.Label, To: env.Profile.Label()}
	}

	carryOnce(ctx, env, src, from, &note, had)
	if note.Armed || note.Handle != "" || note.Channels > 0 || note.Elsewhere || note.NotReadable > 0 || note.OverCap > 0 || len(note.Retry) > 0 {
		note.Told = false
	} else {
		note.Told = true
	}

	if err := writeJSONFile(carriedPath(env), note); err != nil {
		logLine(env, "profile-carry", err.Error())
		return
	}

	logLine(env, "profile-carry", fmt.Sprintf("from profile %s: armed=%v handle=%v channels=%d not readable=%d over limit=%d unchecked=%d",
		note.From, note.Armed, note.Handle != "", note.Channels, note.NotReadable, note.OverCap, len(note.Retry)))
}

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

// carryOnce moves the state. On a retry only the unchecked channels are
// looked at again.
func carryOnce(ctx context.Context, env Env, src carrySource, from seatState, note *carryNote, retry bool) {
	if !retry {
		carryArmed(env, from, note)
		carryHandle(env, from, note)
	}

	// A channel id means something only in the installation that made it.
	// Another installation is never asked about an id of this one.
	if !sameInstallation(src.Directory, env.Directory) {
		note.Elsewhere = len(from.subs) > 0
		return
	}

	carryChannels(ctx, env, from, note, retry)
}

// carryArmed carries the armed marker. A disarm in either profile wins.
func carryArmed(env Env, from seatState, note *carryNote) {
	if !from.armed || from.disarmed || markerSet(disarmedPath(env)) || markerSet(armedPath(env)) {
		return
	}

	if err := writeMarker(armedPath(env)); err != nil {
		logLine(env, "profile-carry", "arm: "+err.Error())
		return
	}

	note.Armed = true
}

// carryHandle carries the session's chosen handle. A default made from the
// folder is not a choice and does not travel.
func carryHandle(env Env, from seatState, note *carryNote) {
	if from.handle == "" || from.auto {
		return
	}

	if have := Participant(env); have != "" && !markerSet(autoHandlePath(env)) {
		return
	}

	if _, err := SetParticipant(env, from.handle); err != nil {
		logLine(env, "profile-carry", "handle: "+err.Error())
		return
	}

	note.Handle = from.handle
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
func carryChannels(ctx context.Context, env Env, from seatState, note *carryNote, retry bool) {
	want := from.subs
	if retry {
		want = slices.DeleteFunc(slices.Clone(want), func(s Subscription) bool { return !slices.Contains(note.Retry, s.ID) })
		note.Retry = nil
		note.Tries++
	}

	// What this session follows already, or left by hand, is not touched.
	have := map[string]bool{}
	for _, s := range Subscriptions(env) {
		have[s.ID] = true
	}

	want = slices.DeleteFunc(slices.Clone(want), func(s Subscription) bool { return s.ID == "" || have[s.ID] })
	if len(want) == 0 {
		return
	}

	st, err := carryStore(env)
	if err != nil {
		logLine(env, "profile-carry", "store: "+err.Error())
		for _, s := range want {
			note.Retry = append(note.Retry, s.ID)
		}

		giveUpRetries(note)
		return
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
			carryChannel(env, s, heads[i], nameOf, note)
		}
	}

	giveUpRetries(note)
}

// giveUpRetries stops asking after carryTries starts.
func giveUpRetries(note *carryNote) {
	if note.Tries >= carryTries {
		note.NotReadable += len(note.Retry)
		note.Retry = nil
	}
}

// carryChannel follows one readable channel in this session.
func carryChannel(env Env, s Subscription, head store.Position, nameOf map[string]string, note *carryNote) {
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

	as := Participant(env)
	if as == "" && ValidHandle(s.Participant) == nil {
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

	note.Channels++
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

	if n, ok := readCarried(env); !ok || n.Told {
		return ""
	}

	unlock, ok := lockCarry(env)
	if !ok {
		return ""
	}

	defer unlock()
	n, ok := readCarried(env)
	if !ok || n.Told {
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

	s := fmt.Sprintf("This session changed profile (%s → %s): kept %s.", n.From, n.To, listWords(kept))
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
