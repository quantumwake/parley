package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/quantumwake/parley/pkg/event"
)

// Several Claude Code sessions on one machine share one identity and one
// data directory. What must not be shared between them is where each one
// has read up to and the handle each one speaks under, or one session
// consumes the posts another was waiting for and renames it. So a
// subscription has two halves:
//
//	<data>/subscriptions/<name>                        the machine record: what is followed, and in which mode
//	<data>/subscriptions/.sessions/<session>/<name>    one session's cursor and handle
//
// A new session starts at the machine record's watermark, the furthest
// any session here has read (newSessionCursor), so it is not replayed the
// whole history. The machine record's cursor is the plain terminal's
// position (handled.go): a session moves it only across rows it handled
// with no gap from it.

// sessionState is one session's half of a subscription.
type sessionState struct {
	Cursor      int64  `json:"cursor"`
	Participant string `json:"participant,omitempty"`
	// Mode and DigestPick are this session's own: a `join --mode digest`
	// in one session must not quiet the channel for every session on the
	// machine.
	Mode       string `json:"mode,omitempty"`
	DigestPick string `json:"digest_pick,omitempty"`
	SeenMs     int64  `json:"seen_ms"`
	Joined     bool   `json:"joined"`
	// Backlog and Floor are a viewer's (viewer.go), set when it first has
	// a cursor here and kept. Floor is the backstop then: at or below it, it
	// shows only what the old terminal left unsettled. Backlog is how far
	// the agent sessions had read: at or below it, it skips what they
	// handled. Above it, it shows everything.
	Backlog int64 `json:"backlog,omitempty"`
	Floor   int64 `json:"floor,omitempty"`
}

func sessionsDir(env Env) string { return filepath.Join(subsDir(env), ".sessions") }

func sessionFile(env Env, name string) string {
	return filepath.Join(sessionsDir(env), env.Session, filepath.Base(subFile(env, name)))
}

func readSession(env Env, name string) (sessionState, bool) {
	b, err := os.ReadFile(sessionFile(env, name))
	if err != nil {
		return sessionState{}, false
	}

	var st sessionState
	return st, json.Unmarshal(b, &st) == nil
}

// writeJSONFile replaces path atomically. The temporary name is unique per
// process, because sessions write the same machine record concurrently.
func writeJSONFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	b, _ := json.MarshalIndent(v, "", "  ")
	tmp := path + ".tmp" + strconv.Itoa(os.Getpid())
	if err := writeFile(tmp, b, 0o600); err != nil {
		// A full disk creates the file and fails the write: do not leave
		// an empty temp file behind for every save that failed.
		_ = os.Remove(tmp)
		return err
	}

	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	return nil
}

// writeFile is the write writeJSONFile makes. Tests stand in a disk that
// creates the file and then fails the write, as a full one does.
var writeFile = os.WriteFile

// errCursorSave marks a read position that could not be written. The rows
// are then delivered again on every round until it can, so it is said, not
// swallowed (a full disk).
var errCursorSave = errors.New("cannot save where this session read up to")

// cursorSaveError wraps a failed save of one conversation's position.
func cursorSaveError(name string, err error) error {
	return fmt.Errorf("%w in %s (%v); these posts will come again until it can, so free space and run the wait again", errCursorSave, name, err)
}

// saveHandled saves a session's cursor after it handled the rows up to
// s.Cursor, under the handled lock. The machine cursor, which is also the
// terminal's position (handled.go), moves with it only as far as the
// terminal may skip: across rows this session handled with no gap from the
// machine cursor (it read from prev, at or behind it), and not past a row
// it dropped, which nobody here has handled. Its mode and handle are its
// own; the machine record's are never a session's to change, and a follow
// left meanwhile is not brought back.
func saveHandled(env Env, s Subscription, prev int64, drops []int64) error {
	// Everything passed but the drops is this session's: claimed in one
	// span, so the terminal behind it skips it (handled.go). A viewer
	// claims nothing.
	if err := claimPassed(env, s, prev, s.Cursor, drops); err != nil {
		return err
	}

	var backlog, floor int64
	if st, ok := readSession(env, s.Name); ok {
		backlog, floor = st.Backlog, st.Floor
	}

	markSeat(env)
	if err := writeJSONFile(sessionFile(env, s.Name), sessionState{Cursor: s.Cursor, Participant: s.Participant, Mode: s.Mode, DigestPick: s.DigestPick, SeenMs: time.Now().UnixMilli(), Joined: true, Backlog: backlog, Floor: floor}); err != nil {
		return err
	}

	machine, ok := readMachine(env, s.Name)
	if !ok || machine.ID != s.ID {
		return nil
	}

	// A viewer printed what it passed, so it settles what the old terminal
	// left behind there; it never moves the watermark, which is where a
	// new agent session starts (viewer.go).
	viewer := isViewer(env)
	if viewer {
		if err := settleLeft(env, s, prev, s.Cursor, drops); err != nil {
			return err
		}
	}

	moved := false
	if s.Cursor > machine.Watermark && !viewer {
		machine.Watermark, moved = s.Cursor, true
	}

	// A session's drops (a digest's chatter) are nobody's here yet, so the
	// backstop stops before them. A viewer's are its person's own choice,
	// as the plain terminal's digest mode was: it moves past them, or a
	// digest follow would hold the backstop and every new tab would print
	// the same history again.
	limit := s.Cursor
	for _, d := range drops {
		if !viewer && d > prev && d-1 < limit {
			limit = d - 1
		}
	}

	if prev <= machine.Cursor && limit > machine.Cursor {
		machine.Cursor, moved = limit, true
	}

	if !moved {
		return nil
	}

	return writeJSONFile(subFile(env, s.Name), machine)
}

// newSessionCursor is where a session with no cursor of its own on m starts:
// the furthest any session here has read, or the terminal's position when
// no session has read further.
func newSessionCursor(m Subscription) int64 { return max(m.Cursor, m.Watermark) }

// placeSub records where a reader starts or what it is called, without
// handling anything: a join, a session inheriting the machine's follows, a
// handle. It never moves the machine cursor, which only handling moves (a
// session's delivery or the terminal's claim, handled.go): a session that
// joins at the head must not carry the terminal past posts nobody here has
// handled. A follow with no machine record yet gets one from s.
func placeSub(env Env, s Subscription) error {
	machine, ok := readMachine(env, s.Name)
	if ok && machine.ID != s.ID {
		// The name now means another conversation: what this machine had
		// on the old one does not carry over.
		ok = false
		_ = os.Remove(handledFile(env, s.Name))
	}

	if env.Session == "" {
		if ok {
			s.Cursor = machine.Cursor
		}

		return writeJSONFile(subFile(env, s.Name), s)
	}

	// A viewer's backlog is set when it first has a cursor here, and kept.
	var backlog, floor int64
	if st, had := readSession(env, s.Name); had {
		backlog, floor = st.Backlog, st.Floor
	} else if ok && isViewer(env) {
		floor, backlog = viewerMarks(machine)
	}

	markSeat(env)
	if err := writeJSONFile(sessionFile(env, s.Name), sessionState{Cursor: s.Cursor, Participant: s.Participant, Mode: s.Mode, DigestPick: s.DigestPick, SeenMs: time.Now().UnixMilli(), Joined: true, Backlog: backlog, Floor: floor}); err != nil {
		return err
	}

	if ok {
		return nil
	}

	machine = s
	machine.Participant = ""
	return writeJSONFile(subFile(env, s.Name), machine)
}

func readMachine(env Env, name string) (Subscription, bool) {
	b, err := os.ReadFile(subFile(env, name))
	if err != nil {
		return Subscription{}, false
	}

	var s Subscription
	return s, json.Unmarshal(b, &s) == nil && s.ID != ""
}

// inheritMachineFollows gives a new session the identity's machine
// follows. Resume (overlay already exists) and an explicit leave in this
// session are left alone. Cursor is the machine watermark so the session
// is not replayed the whole history. Handle is not copied from a sibling.
func inheritMachineFollows(env Env) int {
	if env.Session == "" {
		return 0
	}

	machine := env
	machine.Session = ""
	n := 0
	for _, s := range Subscriptions(machine) {
		if _, ok := readSession(env, s.Name); ok {
			continue
		}
		s.Participant = ""
		s.Cursor = newSessionCursor(s)
		if err := placeSub(env, s); err != nil {
			continue
		}
		n++
	}
	return n
}

// overlaySession replaces the machine record's cursor, handle and mode with
// this session's, when it has them. A session never inherits another
// session's handle, and a session record from before modes were per session
// keeps the machine's.
func overlaySession(env Env, s Subscription) Subscription {
	if env.Session == "" {
		return s
	}

	s.Participant = ""
	st, ok := readSession(env, s.Name)
	if !ok && isViewer(env) {
		s.Cursor = viewerStart(env, s) // not seated here yet (seatViewer)
	}

	if ok {
		s.Cursor, s.Participant = st.Cursor, st.Participant
		if ValidHandle(s.Participant) != nil {
			s.Participant = "" // a flag stored as a name before handles were checked
		}
		if st.Mode != "" {
			s.Mode, s.DigestPick = st.Mode, st.DigestPick
		}
	}

	return s
}

// lockDelivery takes this session's delivery lock, waiting briefly for a
// delivery already running. Outside a session there is nothing to share.
func lockDelivery(env Env) (unlock func(), ok bool) {
	if env.Session == "" {
		return func() {}, true
	}

	dir := filepath.Join(sessionsDir(env), env.Session)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return func() {}, true
	}

	markSeat(env)
	deadline := time.Now().Add(5 * time.Second)
	for {
		f, err := tryLock(filepath.Join(dir, ".deliver.lock"))
		if err == nil {
			return func() { f.Close() }, true
		}

		if !errors.Is(err, errLocked) {
			return func() {}, true // no lock available on this filesystem: deliver unguarded
		}

		if time.Now().After(deadline) {
			return nil, false
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// removeSessions drops every session's half of a subscription.
func removeSessions(env Env, name string) {
	dirs, _ := os.ReadDir(sessionsDir(env))
	for _, d := range dirs {
		_ = os.Remove(filepath.Join(sessionsDir(env), d.Name(), filepath.Base(subFile(env, name))))
	}
}

// fromMe answers whether a row is a post this session wrote, by one rule:
// the same session id. Every parley process has a session (a terminal's
// or a script's is derived, procsession), so sessions that share an
// identity, a person's terminal tabs among them, see each other's posts.
//
// A post with no session id came from an older client, most often a plain
// terminal before every process had a session. It is nobody's: it is
// shown, to its own author's terminal too. Deciding it by identity would
// hide it from every session of that identity on every machine, which is
// the bug this rule replaced; showing an old post to its writer once is
// the cheaper mistake.
func fromMe(env Env, _ string, e event.Event) bool {
	if !e.IsPost() || e.SessionID == "" {
		return false
	}

	return e.SessionID == env.Session
}

// shortSession is the display form of a session id.
func shortSession(id string) string {
	if len(id) > 8 {
		return id[:8]
	}

	return id
}
