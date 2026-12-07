package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/event"
)

// What is handled on this machine. One identity on one machine has one
// plain terminal and any number of agent sessions. Each post is handled
// once between the terminal and the sessions: a post a session here handled
// is never printed by the terminal, and a post the terminal printed is
// never delivered to a session here. Sessions among themselves each see
// every post; that is a seat's own view and is unchanged. A post addressed
// to a session's handle (or its session id) belongs to that session: the
// terminal never takes it.
//
// The records, per followed conversation:
//
//	<data>/subscriptions/<name>              the machine record. Its cursor is the terminal's
//	                                         position, and the furthest point a session here
//	                                         has handled without a gap (saveSub)
//	<data>/subscriptions/.handled/<name>     the conversation id, the positions the terminal
//	                                         claimed (sessions skip them) and the positions
//	                                         sessions claimed (the terminal skips them)
//
// One lock, <data>/subscriptions/.handled.lock, makes deciding atomic
// across processes. Every deliverer that decides (a wait's round for each
// waiter, a hook's inject or Stop hold, a `parley read` that moves the
// cursor) holds it from reading its cursor to advancing it. Inside it the
// order is always: claim, then keep a copy, then move the cursor; a claim
// that cannot be written takes nothing. The lock is never held across a
// print to a slow pipe or a gate: the posts are claimed into a held copy
// under it and printed after. A deliverer that cannot have it within
// handledLockWait (or before its context ends) delivers nothing that
// round and moves nothing: the posts stay for its next round.
//
// On Windows the lock is a file opened with no sharing (lock_windows.go),
// which excludes a second opener the same way.
//
// Where "no loss" ends: a post handed to a session counts as handled once
// the session's hook has written it out, or its wait has printed it; the
// host does not acknowledge reading it. A left post is read again from the
// terminal's wait every round until it is settled, so a post left to a
// session that stays live and never reads it costs a read back to it each
// round. Only the terminal's wait looks at left posts again: a terminal
// take through a hook or `parley read` writes them down and does not.

// handledLockWait bounds how long a deliverer waits for the lock. A hook
// must not hang its host's turn.
var handledLockWait = 2 * time.Second

// maxClaimSpans bounds each claim list. Spans past it are dropped oldest
// first. A session that comes back from further behind than the terminal's
// list reaches would be handed those posts again, and the terminal behind
// a session's list would print them again: a duplicate, never a loss.
// Session claims at or below the machine cursor are dropped as well: the
// terminal never reads behind it.
const maxClaimSpans = 512

func handledLockPath(env Env) string { return filepath.Join(subsDir(env), ".handled.lock") }

func handledFile(env Env, name string) string {
	return filepath.Join(subsDir(env), ".handled", filepath.Base(subFile(env, name)))
}

// lockHandled takes the machine's handled lock, waiting up to
// handledLockWait or until ctx ends. release may be called more than once.
// A filesystem with no locks delivers unguarded, as lockDelivery does.
func lockHandled(ctx context.Context, env Env) (release func(), ok bool) {
	if err := os.MkdirAll(subsDir(env), 0o700); err != nil {
		return func() {}, true
	}

	deadline := time.Now().Add(handledLockWait)
	for {
		f, err := tryLock(handledLockPath(env))
		if err == nil {
			var once sync.Once
			return func() { once.Do(func() { f.Close() }) }, true
		}

		if !errors.Is(err, errLocked) {
			return func() {}, true
		}

		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, false
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// span is a run of positions (pendingPost.pos, inclusive). A session's
// carries its session id: the terminal honours it only while that session
// is live or its cursor has passed the position (heldBy).
type span struct {
	Lo  int64  `json:"lo"`
	Hi  int64  `json:"hi"`
	Sid string `json:"sid,omitempty"`
}

type claims []span

func (c claims) has(pos int64) bool {
	for _, s := range c {
		if pos >= s.Lo && pos <= s.Hi {
			return true
		}
	}

	return false
}

func (c claims) add(pos int64, sid string) claims {
	for _, s := range c {
		if s.Sid == sid && pos >= s.Lo && pos <= s.Hi {
			return c
		}
	}

	for i := len(c) - 1; i >= 0; i-- {
		if c[i].Sid == sid && c[i].Hi+1 == pos {
			c[i].Hi = pos
			return c
		}
	}

	return append(c, span{Lo: pos, Hi: pos, Sid: sid})
}

// without drops the given positions, splitting spans around them.
func (c claims) without(positions map[int64]bool) claims {
	var out claims
	for _, s := range c {
		lo := s.Lo
		for p := s.Lo; p <= s.Hi; p++ {
			if !positions[p] {
				continue
			}

			if p > lo {
				out = append(out, span{Lo: lo, Hi: p - 1, Sid: s.Sid})
			}

			lo = p + 1
		}

		if lo <= s.Hi {
			out = append(out, span{Lo: lo, Hi: s.Hi, Sid: s.Sid})
		}
	}

	return out
}

// keepAbove is above, keeping a span that holds a post still left: the
// terminal looks at that post again, and a session's claim on it is what
// says a session here already handled it.
func (c claims) keepAbove(floor int64, left []leftPost) claims {
	out := c[:0]
	for _, s := range c {
		keep := s.Hi > floor
		for _, l := range left {
			keep = keep || (l.Pos >= s.Lo && l.Pos <= s.Hi)
		}

		if keep {
			out = append(out, s)
		}
	}

	if len(out) > maxClaimSpans {
		out = out[len(out)-maxClaimSpans:]
	}

	return out
}

// above drops the spans at or below floor, and the oldest past the cap.
func (c claims) above(floor int64) claims {
	out := c[:0]
	for _, s := range c {
		if s.Hi > floor {
			out = append(out, s)
		}
	}

	if len(out) > maxClaimSpans {
		out = out[len(out)-maxClaimSpans:]
	}

	return out
}

// leftPost is a post the terminal left to the session it is addressed to
// (terminalLeaves). The terminal's cursor may pass it; each round the
// terminal looks at it again, and takes it once that session no longer
// will (it left the conversation, or is gone) without having read it.
type leftPost struct {
	Pos int64  `json:"pos"`
	Sid string `json:"sid"`
}

// handledRec is one conversation's claims. ID guards against a name that
// was left and joined again for another conversation: a record whose id
// does not match is read as empty.
type handledRec struct {
	ID       string     `json:"id"`
	Terminal claims     `json:"terminal,omitempty"`
	Sessions claims     `json:"sessions,omitempty"`
	Left     []leftPost `json:"left,omitempty"`
}

func readHandled(env Env, s Subscription) handledRec {
	b, err := os.ReadFile(handledFile(env, s.Name))
	if err != nil {
		return handledRec{ID: s.ID}
	}

	var r handledRec
	if json.Unmarshal(b, &r) != nil || r.ID != s.ID {
		return handledRec{ID: s.ID}
	}

	return r
}

func writeHandled(env Env, name string, r handledRec) error {
	floor := int64(0)
	if m, ok := readMachine(env, name); ok {
		floor = m.Cursor
	}

	r.Terminal = r.Terminal.above(0)
	r.Sessions = r.Sessions.keepAbove(floor, r.Left)
	if err := writeJSONFile(handledFile(env, name), r); err != nil {
		return fmt.Errorf("cannot record what was handled in %s: %w", name, err)
	}

	return nil
}

// claimView is what one reader must skip on one conversation.
type claimView struct {
	spans claims
	// For the terminal, a session's claim holds while that session is
	// live or has read past the position: a session that claimed and died
	// before its cursor moved has not handled the post.
	heldBy func(sid string, pos int64) (firm, live bool)
}

func (v claimView) has(pos int64) bool {
	held, _ := v.holds(pos)
	return held
}

// holds says pos is claimed, and, when the claim holds only because its
// session is live (it has not read that far), which session: the terminal
// writes such a post down as left (leftPost), to take it if that session
// goes without reading it.
func (v claimView) holds(pos int64) (bool, string) {
	byLife := ""
	for _, s := range v.spans {
		if pos < s.Lo || pos > s.Hi {
			continue
		}

		if v.heldBy == nil || s.Sid == "" {
			return true, ""
		}

		firm, live := v.heldBy(s.Sid, pos)
		if firm {
			return true, ""
		}

		if live && byLife == "" {
			byLife = s.Sid
		}
	}

	return byLife != "", byLife
}

// othersClaimed is what env must skip on s: for a session, what the
// terminal printed; for the terminal, what sessions here handled. Read it
// under the handled lock.
func othersClaimed(env Env, s Subscription) claimView {
	if isViewer(env) {
		return viewerClaims(env, s)
	}

	r := readHandled(env, s)
	if env.Session != "" {
		return claimView{spans: r.Terminal}
	}

	live := map[string]bool{}
	return claimView{spans: r.Sessions, heldBy: func(sid string, pos int64) (bool, bool) {
		if st, ok := readSession(envForSession(env, sid), s.Name); ok && st.Cursor >= pos {
			return true, false
		}

		l, seen := live[sid]
		if !seen {
			l = seatLive(env, sid)
			live[sid] = l
		}

		return false, l
	}}
}

// claimHandled records the posts env is about to hand over, so the other
// side here does not take them too. Call it under the handled lock, before
// the copy is kept and before the cursor moves; on an error take nothing.
func claimHandled(env Env, items []pendingPost) error {
	if isViewer(env) {
		return nil // a viewer never takes a post from anyone (viewer.go)
	}

	return eachConversation(items, func(sub Subscription, positions []int64) error {
		r := readHandled(env, sub)
		for _, p := range positions {
			if env.Session == "" {
				r.Terminal = r.Terminal.add(p, "")
			} else {
				r.Sessions = r.Sessions.add(p, env.Session)
			}
		}

		return writeHandled(env, sub.Name, r)
	})
}

// unclaimHandled takes back a claim whose copy could not be written: the
// posts were not handed over after all.
func unclaimHandled(env Env, items []pendingPost) {
	if isViewer(env) {
		return
	}

	_ = eachConversation(items, func(sub Subscription, positions []int64) error {
		r := readHandled(env, sub)
		drop := map[int64]bool{}
		for _, p := range positions {
			drop[p] = true
		}

		if env.Session == "" {
			r.Terminal = r.Terminal.without(drop)
		} else {
			r.Sessions = r.Sessions.without(drop)
		}

		return writeHandled(env, sub.Name, r)
	})
}

// claimPassed claims for a session every row it passed from prev to end
// but the ones it dropped: its own posts and the terminal's are not the
// terminal's to print either, and one span is kept instead of one per gap.
func claimPassed(env Env, s Subscription, prev, end int64, drops []int64) error {
	if env.Session == "" || isViewer(env) || end <= prev {
		return nil
	}

	dropped := map[int64]bool{}
	for _, d := range drops {
		dropped[d] = true
	}

	r := readHandled(env, s)
	for p := prev + 1; p <= end; p++ {
		if !dropped[p] {
			r.Sessions = r.Sessions.add(p, env.Session)
		}
	}

	return writeHandled(env, s.Name, r)
}

func eachConversation(items []pendingPost, do func(Subscription, []int64) error) error {
	type conv struct {
		sub       Subscription
		positions []int64
	}

	var order []string
	byName := map[string]*conv{}
	for _, it := range items {
		c := byName[it.sub.Name]
		if c == nil {
			c = &conv{sub: it.sub}
			byName[it.sub.Name] = c
			order = append(order, it.sub.Name)
		}

		c.positions = append(c.positions, it.pos)
	}

	for _, name := range order {
		if err := do(byName[name].sub, byName[name].positions); err != nil {
			return err
		}
	}

	return nil
}

// SeatLiveFor is how recently a session must have been seen (a hook ran
// for it) to count as live when no process of it answers. A live session
// keeps the posts addressed to it, and its claims hold for the terminal.
const SeatLiveFor = 2 * time.Hour

// seatLive says the session sid on this machine is still there: its wait
// holds its lock, the process its hooks run under answers, or a hook ran
// for it within SeatLiveFor. A viewer is there while its owning process
// runs (viewer.go).
func seatLive(env Env, sid string) bool {
	if sid == "" || sid == terminalSeat {
		return false
	}

	if seatIsViewer(env, sid) {
		return viewerLive(env, sid)
	}

	senv := envForSession(env, sid)
	if WaitLive(senv) {
		return true
	}

	p := readPresence(senv)
	if p.OwnerPID != 0 && processAlive(p.OwnerPID) {
		return true
	}

	return p.AtMs != 0 && time.Since(time.UnixMilli(p.AtMs)) < SeatLiveFor
}

// localSeat is one agent session on this machine, by the names a post can
// address it by.
type localSeat struct{ participant, session string }

// localSeats answers the live sessions on this machine with their
// handles: the session's own and any one conversation's `--as`. A session
// that is gone addresses nothing here. Work it out once a round, and only
// for a terminal.
func localSeats(env Env) []localSeat {
	entries, err := os.ReadDir(sessionsDir(env))
	if err != nil {
		return nil
	}

	var out []localSeat
	for _, e := range entries {
		if !e.IsDir() || e.Name() == terminalSeat || !seatLive(env, e.Name()) {
			continue
		}

		senv := envForSession(env, e.Name())
		out = append(out, localSeat{participant: Participant(senv), session: e.Name()})
		for _, s := range Subscriptions(senv) {
			if s.Participant != "" {
				out = append(out, localSeat{participant: s.Participant, session: e.Name()})
			}
		}
	}

	return out
}

// terminalSeat is the directory name of the plain terminal's state beside
// the sessions' (waitDir).
const terminalSeat = "_terminal"

// terminalLeaves says the terminal leaves the post at pos on s to a
// session here, and which: one it is addressed to by that session's
// handle or session id, that follows this conversation, has not read it
// yet, and is live. Addressing the identity itself, or everyone, names no
// one session. Any other post is the terminal's to take.
func terminalLeaves(env Env, s Subscription, e event.Event, pos int64, seats []localSeat) (string, bool) {
	identity := authorOf(env)
	for _, to := range recipients(e) {
		if toEveryone(to) || strings.TrimSpace(to) == identity {
			continue
		}

		for _, seat := range seats {
			if !addressesMe(to, identity, seat.participant, seat.session) {
				continue
			}

			st, ok := readSession(envForSession(env, seat.session), s.Name)
			if ok && st.Joined && st.Cursor < pos {
				return seat.session, true
			}
		}
	}

	return "", false
}

// recordLeft keeps, under the handled lock and before the terminal's
// cursor moves, the posts it left to sessions this round, and forgets the
// ones it has now settled (taken, or read by their session).
func recordLeft(env Env, s Subscription, left []leftPost, settled map[int64]bool) error {
	if len(left) == 0 && len(settled) == 0 {
		return nil
	}

	r := readHandled(env, s)
	var keep []leftPost
	have := map[int64]bool{}
	for _, l := range r.Left {
		if !settled[l.Pos] {
			keep = append(keep, l)
			have[l.Pos] = true
		}
	}

	for _, l := range left {
		if !have[l.Pos] {
			keep = append(keep, l)
			have[l.Pos] = true
		}
	}

	r.Left = keep
	return writeHandled(env, s.Name, r)
}

// leftPositions is the posts the terminal has left on s, by position.
func leftPositions(env Env, s Subscription) map[int64]string {
	r := readHandled(env, s)
	out := make(map[int64]string, len(r.Left))
	for _, l := range r.Left {
		out[l.Pos] = l.Sid
	}

	return out
}

// A held copy is what a reader keeps while it prints: if it dies mid-print
// the next reader shows the posts. Its name carries the holder's pid, so a
// reader of the same seat adopts it only once the holder is gone, or once
// the holder let it go (pid 0) after a print that failed:
//
//	<seat>/wake.held.<pid>.<nanotime>               the terminal's (printed by its next wait)
//	<seat>/delivering.read.<pid>.<nanotime>.jsonl   a session's read (shown at its next turn)
//	<seat>/delivering.turn.<pid>.<nanotime>.jsonl   a hook's take until its output is written
const (
	heldWakePrefix = "wake.held."
	heldReadPrefix = "delivering.read."
	heldTurnPrefix = "delivering.turn."
)

// turnStale is how long another process's turn copy is left to it: a hook
// writes its output within its budget (promptInjectBudget) or is killed.
const turnStale = time.Minute

// heldByMe says a held file (named after its prefix) is this process's.
func heldByMe(rest string) bool {
	return strings.HasPrefix(rest, strconv.Itoa(os.Getpid())+".")
}

// writeHeld writes b to a new held file dir/<prefix><pid>.<nanotime><suffix>
// through a temporary name, so no reader sees it half written.
func writeHeld(dir, prefix, suffix string, b []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	path := filepath.Join(dir, fmt.Sprintf("%s%d.%020d%s", prefix, os.Getpid(), time.Now().UnixNano(), suffix))
	tmp := filepath.Join(dir, ".held.tmp"+strconv.Itoa(os.Getpid()))
	if err := writeFile(tmp, b, 0o600); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}

	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}

	return path, nil
}

// letHeldGo hands a held copy whose print failed to the next reader now,
// rather than when this process exits.
func letHeldGo(path, prefix string) {
	dir, base := filepath.Split(path)
	rest := strings.TrimPrefix(base, prefix)
	if i := strings.IndexByte(rest, '.'); i >= 0 {
		_ = os.Rename(path, filepath.Join(dir, prefix+"0"+rest[i:]))
	}
}

// heldAdoptable says a held file named base (after its prefix) is no
// longer its holder's: let go (pid 0) or the holder is gone.
func heldAdoptable(rest string) bool {
	i := strings.IndexByte(rest, '.')
	if i <= 0 {
		return true
	}

	pid, err := strconv.Atoi(rest[:i])
	if err != nil {
		return true
	}

	return pid == 0 || (pid != os.Getpid() && !processAlive(pid))
}
