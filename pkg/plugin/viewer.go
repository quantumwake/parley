package plugin

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/procsession"
)

// A viewer is a session parley derived for a process no agent host named:
// a terminal tab, a cron run, a script (pkg/procsession). It is a seat of
// its own, with its own cursor and handle, beside the agent sessions:
//
//	<data>/subscriptions/.sessions/<derived id>/owner.json   the owning process (pid, start, tty)
//
// What it sees, and what it never does:
//
//   - Its `parley wait` and `parley read` show every post in the
//     conversations this machine follows except the ones written in this
//     session, whether or not an agent session here handled them.
//   - It never takes a post from an agent session: it claims nothing
//     (handled.go), so the "handled once" rule stays among the agent
//     sessions and the machine backstop, and it never moves the watermark
//     a new agent session starts at.
//   - It carries the machine backstop (the old plain terminal's cursor,
//     the machine record's): a new viewer starts there, and in the part of
//     its backlog the agent sessions had already read when it started, it
//     skips what they handled, as the terminal did. Moving on from there
//     gap-free moves the backstop, as a session's handling does. So a post
//     no agent session here took is still printed by some viewer.
//   - What it held for printing and could not print, and what a dead
//     viewer or the old `_terminal` seat left, the next viewer's wait
//     prints (takeWake): a viewer's tab may be gone by then.
//
// Follows stay per machine, as they were for the terminal: a join or leave
// in any tab is the machine's, and every tab sees the same conversations.

// isViewer says env's session is a derived one (seatIsViewer).
func isViewer(env Env) bool { return seatIsViewer(env, env.Session) }

// viewerSeats remembers the seats found to be viewers: a seat's owner.json,
// once written, stays until the seat is swept whole.
var viewerSeats sync.Map

// seatIsViewer says sid is a derived session. This process knows its own
// (derivedSession); another process's is known by its seat's owner.json,
// which every viewer writes before it keeps anything in its seat
// (markSeat). The id's shape (a version 8 UUID) is only a first filter: a
// host's or a person's id that happens to have that shape has no owner
// record, so it is never taken for a viewer.
func seatIsViewer(env Env, sid string) bool {
	if sid == "" || !procsession.IsDerived(sid) {
		return false
	}

	if sid == derivedSession() {
		return true
	}

	key := sessionsDir(env) + "\x00" + sid
	if _, ok := viewerSeats.Load(key); ok {
		return true
	}

	if _, err := os.Stat(seatOwnerFile(env, sid)); err != nil {
		return false
	}

	viewerSeats.Store(key, true)
	return true
}

// IsViewer is isViewer for the command line.
func IsViewer(env Env) bool { return isViewer(env) }

// agentSession is env's session when an agent host named it, "" for a
// viewer or no session.
func agentSession(env Env) string {
	if isViewer(env) {
		return ""
	}

	return env.Session
}

// printsLikeTerminal says env's held copies are terminal text printed by
// its seat's next wait, not lines shown at an agent's next turn: the
// session-less terminal's, and a viewer's, which has no turns.
func printsLikeTerminal(env Env) bool { return env.Session == "" || isViewer(env) }

func seatOwnerFile(env Env, sid string) string {
	return filepath.Join(sessionsDir(env), sid, "owner.json")
}

// markSeat records, once, which process owns this viewer seat: it says
// the seat is a viewer (seatIsViewer), it is live while that process runs
// (seatLive), and it is shown by its terminal's name. Every path that
// keeps something in a viewer's seat calls it first: a seat with state and
// no owner record would be read as an agent's. Only the owning run's own
// processes write it.
func markSeat(env Env) { markSeatID(env, env.Session) }

// markSeatID is markSeat for a session named apart from env (a pin).
func markSeatID(env Env, sid string) {
	if sid == "" || sid != derivedSession() {
		return
	}

	path := seatOwnerFile(env, sid)
	if _, err := os.Stat(path); err == nil {
		return
	}

	_, o := procsession.Self()
	_ = writeJSONFile(path, o)
}

func readSeatOwner(env Env, sid string) (procsession.Owner, bool) {
	b, err := os.ReadFile(seatOwnerFile(env, sid))
	if err != nil {
		return procsession.Owner{}, false
	}

	var o procsession.Owner
	return o, json.Unmarshal(b, &o) == nil && o.PID > 0
}

// viewerLive says a viewer seat's owning process still runs, or its wait
// does.
func viewerLive(env Env, sid string) bool {
	if o, ok := readSeatOwner(env, sid); ok && procsession.Alive(o) {
		return true
	}

	return WaitLive(envForSession(env, sid))
}

// SeatName is how a seat is shown: an agent session by its short id, a
// viewer by its terminal (tty:ttys003) or owning process (proc:4242),
// and the old plain terminal as `terminal`.
func SeatName(env Env, sid string) string {
	switch {
	case sid == "" || sid == terminalSeat:
		return "terminal"
	case !seatIsViewer(env, sid):
		return shortSession(sid)
	}

	if o, ok := readSeatOwner(env, sid); ok {
		return o.Display()
	}

	if own, o := procsession.Self(); own == sid {
		return o.Display()
	}

	return "viewer:" + shortSession(sid)
}

// viewerStart is where a viewer with no cursor of its own on m starts: the
// machine backstop, and further back to the posts the old terminal left to
// a session (leftPositions), which it has not settled.
func viewerStart(env Env, m Subscription) int64 {
	start := m.Cursor
	for pos := range leftPositions(env, m) {
		start = min(start, pos-1)
	}

	return max(start, 0)
}

// viewerMarks are a new viewer's floor and backlog on machine record m:
// the backstop, and the further of it and the agents' watermark.
func viewerMarks(m Subscription) (floor, backlog int64) {
	return m.Cursor, max(m.Watermark, m.Cursor)
}

// viewerClaims is what a viewer skips on s. At or below its floor (the
// backstop when it started) everything was handled or printed already, but
// for the posts the old terminal left to a session and nobody settled.
// Above that, to its backlog (where the agents had read), the posts an
// agent session here has read past, or an older terminal printed. Above
// the backlog, nothing: a viewer shows every post.
func viewerClaims(env Env, s Subscription) claimView {
	var backlog, floor int64
	if st, ok := readSession(env, s.Name); ok {
		backlog, floor = st.Backlog, st.Floor
	} else if m, ok := readMachine(env, s.Name); ok {
		floor, backlog = viewerMarks(m)
	}

	r := readHandled(env, s)
	var spans claims
	for _, sp := range append(append(claims{}, r.Sessions...), r.Terminal...) {
		if sp.Lo > backlog {
			continue
		}

		sp.Hi = min(sp.Hi, backlog)
		spans = append(spans, sp)
	}

	if floor > 0 {
		left := map[int64]bool{}
		for _, l := range r.Left {
			left[l.Pos] = true
		}

		spans = append(spans, claims{{Lo: 1, Hi: floor}}.without(left)...)
	}

	return claimView{spans: spans, heldBy: func(sid string, pos int64) (bool, bool) {
		st, ok := readSession(envForSession(env, sid), s.Name)
		return ok && st.Cursor >= pos, false
	}}
}

// settleLeft forgets the posts the old terminal left to a session that a
// viewer has now passed from prev to end: it printed them (or they were
// handled), so nothing waits on them. Call it under the handled lock.
func settleLeft(env Env, s Subscription, prev, end int64, drops []int64) error {
	r := readHandled(env, s)
	if len(r.Left) == 0 {
		return nil
	}

	dropped := map[int64]bool{}
	for _, d := range drops {
		dropped[d] = true
	}

	settled := map[int64]bool{}
	for _, l := range r.Left {
		if l.Pos > prev && l.Pos <= end && !dropped[l.Pos] {
			settled[l.Pos] = true
		}
	}

	return recordLeft(env, s, nil, settled)
}

// seatViewer gives this viewer, before it reads, a cursor of its own on
// each conversation the machine follows that it has none on yet: at the
// backstop, with the backlog the agent sessions had read by now. Written
// once, so the backlog does not drift while it waits.
func seatViewer(env Env) {
	if !isViewer(env) {
		return
	}

	markSeat(env)
	sweepFromViewer(env)
	machine := env
	machine.Session = ""
	for _, m := range Subscriptions(machine) {
		if _, ok := readSession(env, m.Name); ok {
			continue
		}

		floor, backlog := viewerMarks(m)
		_ = writeJSONFile(sessionFile(env, m.Name), sessionState{Cursor: viewerStart(env, m), Backlog: backlog, Floor: floor, Mode: m.Mode, DigestPick: m.DigestPick, SeenMs: time.Now().UnixMilli(), Joined: true})
	}
}

// orphanSeats are the seat directories whose held and queued copies a
// viewer's wait prints because nobody else will: viewers whose owning
// process is gone, and the old plain terminal's while no wait of an older
// parley holds it.
func orphanSeats(env Env) []string {
	if !isViewer(env) {
		return nil
	}

	entries, _ := os.ReadDir(sessionsDir(env))
	var out []string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || name == env.Session {
			continue
		}

		dir := filepath.Join(sessionsDir(env), name)
		switch {
		case name == terminalSeat:
			if !waitHeld(dir) {
				out = append(out, dir)
			}
		case seatIsViewer(env, name):
			if !viewerLive(env, name) {
				out = append(out, dir)
			}
		}
	}

	return out
}

// sweepViewer removes a dead viewer's seat once nothing in it waits to be
// printed: its cursors, handle and pins were that tab's, and the tab is
// gone. What waits is left for the next viewer's wait (orphanSeats). Only
// a seat whose owner is recorded and gone is removed: with no owner.json
// nothing proves the seat dead, however old it is.
func sweepViewer(env Env, sid string) {
	if !procsession.IsDerived(sid) {
		return
	}

	if _, ok := readSeatOwner(env, sid); !ok || viewerLive(env, sid) {
		return
	}

	dir := filepath.Join(sessionsDir(env), sid)

	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "wake") || strings.HasPrefix(e.Name(), "delivering") {
			return
		}
	}

	_ = os.RemoveAll(dir)
}

// SessionLine is the `session:` line `parley whoami` and `parley status`
// print: the id, and how it was chosen (the variable a host set, or the
// process it was derived from, a viewer).
func SessionLine(env Env) string {
	if env.Session == "" {
		return "none"
	}

	if !isViewer(env) {
		if _, k := hostSession(); k != "" {
			return env.Session + " (from " + k + ")"
		}

		return env.Session
	}

	if own, o := procsession.Self(); own == env.Session {
		return env.Session + " (" + o.Describe() + "; a viewer, shown as " + o.Display() + ")"
	}

	return env.Session + " (derived; a viewer)"
}

// WaitSeatName is how `parley status` names a waiting seat: a viewer by
// its terminal or process, an agent session by its tag.
func WaitSeatName(env Env, sid string) string {
	if seatIsViewer(env, sid) || sid == terminalSeat {
		return SeatName(env, sid)
	}

	return SessionTag(sid)
}

// viewerKeptPath is where an older parley keeps posts for a seat's "next
// prompt": its poller takes every session for an agent's, so when it
// serves a viewer's wait it keeps the posts that need no turn here
// (contextPath) and moves the viewer's cursor past them. A viewer has no
// next prompt, so its own wait and read print them.
func viewerKeptPath(env Env) string {
	return filepath.Join(sessionsDir(env), env.Session, "context.jsonl")
}

// takeKept takes what an older parley kept in this viewer's seat, and what
// a take of it that died left. The caller prints it, or puts it back with
// putKeptBack.
func takeKept(env Env) []keptEntry {
	if !isViewer(env) {
		return nil
	}

	path := viewerKeptPath(env)
	var takes []string
	if taken, ok := takeFile(path); ok {
		takes = append(takes, taken)
	}

	takes = append(takes, strandedTakes(path)...)
	now := spoolNow()
	var all []keptEntry
	for _, taken := range takes {
		all = append(all, readKept(taken, now)...)
	}

	return compactKept(all, now)
}

func putKeptBack(env Env, entries []keptEntry) {
	if len(entries) > 0 {
		writeKept(viewerKeptPath(env), entries)
	}
}

// keptText is kept posts as a wait prints them.
func keptText(entries []keptEntry) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(strings.TrimPrefix(e.Line, "- ") + "\n")
	}

	return b.String()
}

// promoteKept hands what an older parley kept in this viewer's seat to the
// viewer's wait, as a wake file of its own: printed like any delivery, and
// kept until the print lands.
func promoteKept(env Env) {
	entries := takeKept(env)
	if len(entries) == 0 {
		return
	}

	if writeWake(env, keptText(entries)+wakeTrailer(env, len(entries))) != nil {
		putKeptBack(env, entries)
	}
}

// printKept is promoteKept for `parley read`: printed before the rows, and
// put back when the print fails.
func printKept(env Env, w io.Writer) error {
	entries := takeKept(env)
	if len(entries) == 0 {
		return nil
	}

	if _, err := io.WriteString(w, newMarkAuth(env).checkMarks(keptText(entries), judgeNow())); err != nil {
		putKeptBack(env, entries)
		return err
	}

	return nil
}
