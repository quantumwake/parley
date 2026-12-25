package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quantumwake/parley/pkg/clientver"
	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
)

// A Claude Code session receives nothing while it is idle: hooks only run
// around turns. What does wake an idle session is a background shell task
// finishing, so `parley wait` is built to be that task: it blocks until a
// followed conversation has a post from someone else, prints it, and exits.
// The agent handles the posts and starts it again.
//
// Several sessions share one enrolled identity. One process holds the
// identity poller lock. Outbound it is one Scan per followed namespace,
// from the furthest-behind waiter cursor; locally it fans rows out to each
// session's cursor, handle and gates. Other waiters block on a wake file.
// The process that called `parley wait` still exits in that session, so
// each CLI wakes on its own posts. A second wait in the same session
// replaces that session's waiter, not another session's.
//
// A wait that cannot read must not pass for a quiet channel, so it also
// exits to say so: at once when the directory refuses a read (401/403),
// and after WaitMaxFailures failed rounds or WaitNoSuccess of failing
// otherwise — except a transient network error (DNS, dial, timeout).
// Those are the laptop lid: the process stays up, backs off, and keeps
// the cursor. `--on-unreachable=exit` restores the old lost-directory
// exit. The failure is judged per conversation: one unreadable
// conversation is reported once, and the others keep being delivered.
// Each round records its outcome in wait.json, which the Stop hook and
// `parley status` read.

// WaitAdvice tells an agent how to be woken. It is printed after join, and
// said at session start when the machine follows anything.
const WaitAdvice = "to be woken when someone posts, run `parley wait` as a background shell task (Bash run_in_background); it exits with the new posts, so run it again after handling them"

// ClaudeWaitTimeout is the wait a Claude Code session arms. Claude Code
// stops a background task at 30 minutes by default and 2 hours at most,
// and says not to restart one it stopped, so a wait with no deadline dies
// while the seat is idle and stays dead. A wait that ends on its own
// before the cap asks to be re-armed instead.
const ClaudeWaitTimeout = "110m"

// ClaudeBashTimeout is the Bash timeout, in milliseconds, that lets a
// ClaudeWaitTimeout wait run out: the 2 hour maximum.
const ClaudeBashTimeout = "7200000"

// claudeWaitAdvice is WaitAdvice for a Claude Code session.
const claudeWaitAdvice = "to be woken when someone posts, run `parley wait -timeout " + ClaudeWaitTimeout + "` as a background shell task (Bash run_in_background, timeout " + ClaudeBashTimeout + "; Claude Code stops background tasks at 2 hours); it exits with the new posts, or after " + ClaudeWaitTimeout + " with none, so run it again either way"

// kasWaitAdvice is for a kas session: nothing can wake it, and a wait in its
// shell would only hold the shell.
const kasWaitAdvice = "posts reach you with the next prompt and when you finish a turn; kas cannot be woken by a post yet, so do not start `parley wait`"

// OnClaude says this process runs under Claude Code itself, not Grok,
// Codex, Cursor or kas, which can run Claude's plugin and set its variables.
func OnClaude() bool {
	if os.Getenv("CLAUDECODE") != "1" || onKas() {
		return false
	}
	for _, other := range []string{"GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID"} {
		if os.Getenv(other) != "" {
			return false
		}
	}
	return true
}

// WaitAdviceFor is WaitAdvice for a host: Claude Code arms a wait that
// ends before its background-task cap, the others one with no deadline.
func WaitAdviceFor(claude bool) string {
	if claude {
		return claudeWaitAdvice
	}
	if onKas() {
		return kasWaitAdvice
	}
	return WaitAdvice
}

// WaitCommandFor is the command an agent on this host starts to listen.
func WaitCommandFor(cmd string, claude bool) string {
	if claude {
		return cmd + " wait -timeout " + ClaudeWaitTimeout
	}
	return cmd + " wait -timeout 0"
}

// rearm is how a wait's own exit line names the next wait.
func rearm() string {
	return rearmFor(OnClaude())
}

// seatOnClaude says the session's own wait runs under Claude Code, as its
// wait recorded. A session with no recorded wait is this process's host.
func seatOnClaude(env Env) bool {
	if w, ok := readWaitState(waitFile(env)); ok && w.PID != 0 {
		return w.Claude
	}
	return OnClaude()
}

// seatRewake says the session's listener is parley's rewake hook, as its
// waiter recorded: the delivery it is handed ends without asking for a
// `parley wait`.
func seatRewake(env Env) bool {
	w, ok := readWaitState(waitFile(env))
	return ok && w.Rewake
}

// rearmFor names the next wait for a seat on Claude Code or elsewhere.
func rearmFor(claude bool) string {
	if claude {
		return "`parley wait -timeout " + ClaudeWaitTimeout + "` (Bash run_in_background, timeout " + ClaudeBashTimeout + ")"
	}
	return "`parley wait`"
}

// WaitPoll is how often wait checks the conversations.
var WaitPoll = 2 * time.Second

// waitStore opens the store a wait reads; tests put a failing one here.
var waitStore = StoreFromEnv

// waitClaimTimeout bounds how long a new wait waits for the old one to hand
// over: longer than the delivery lock's wait plus a round of reads.
var waitClaimTimeout = 15 * time.Second

// waitYield is how long a wait that saw a claim waits for the claimer to
// take the lock before deciding the claimer is gone and carrying on.
var waitYield = 2 * time.Second

// WaitBeatEvery is how often the poller makes sure of a member host it
// has not heard from, and WaitBeatDeadline how long it gives the answer.
// A host the scan heard from within WaitBeatEvery is not asked at all, so
// in the normal case the beat sends nothing (heartbeat below).
var (
	WaitBeatEvery    = 15 * time.Second
	WaitBeatDeadline = 3 * time.Second
)

// scanReadTimeout bounds one conversation's read in a round: the whole of
// its pages, which is what the client's own timeout bounded per page.
var scanReadTimeout = 30 * time.Second

// scanParallel is how many conversations the poller reads at once. More
// than the hook path's pendingParallel, because a read here can be left
// running past its round (scanner below): a member that hangs holds a
// slot for scanReadTimeout, and the conversations on the other members
// must still have one.
const scanParallel = 8

// Wait blocks until at least one followed conversation (all of them, or
// those named) has rows this session has not seen and did not write, then
// prints them and advances this session's cursors. It returns after
// lifetime with a line asking to be re-armed; lifetime 0 listens until a
// post or a failure. A read failure it cannot ride out is returned as an
// error, so the background task exits non-zero and the agent is told.
func Wait(ctx context.Context, env Env, names []string, lifetime time.Duration, w io.Writer) error {
	_, err := runWait(ctx, env, names, lifetime, w, waitMode{})
	return err
}

// waitMode is what kind of wait runs. The zero value is `parley wait`.
type waitMode struct {
	// rewake is a wait inside Claude Code's asyncRewake hook (rewake.go):
	// a waiter only. It never takes the identity poller lock (the listener
	// reads for it), never re-execs (its stdin is spent), writes to the
	// hook's stderr, and prints nothing unless it delivers.
	rewake bool
	// since is when the rewake hook started: a SessionEnd after it ends it
	// (rewake.go sessionEndedSince).
	since time.Time
	// ended, for a rewake hook whose session ended: called with the
	// session's wait lock still held and the function that lets it go.
	ended func(releaseWait func())
}

// waitOutcome is how a wait ended, for a caller that answers with an exit
// code instead of text (the rewake hook).
type waitOutcome int

const (
	waitEnded     waitOutcome = iota // nothing for the agent: out of time, updated, or an error
	waitDelivered                    // posts were written to the output
	waitReplaced                     // a newer listener holds the session now
)

func runWait(ctx context.Context, env Env, names []string, lifetime time.Duration, w io.Writer, mode waitMode) (out waitOutcome, err error) {
	canDeliver := waitCanDeliver
	take := takeDelivery
	if mode.rewake {
		canDeliver = rewakeCanDeliver
		// Every take, the 500 ms check's included, first asks whether the
		// session ended after this hook started: then it takes nothing.
		take = func(env Env, w io.Writer) error {
			if sessionEndedSince(env, mode.since) {
				return errSessionEnded
			}

			return takeHeld(ctx, env, w)
		}
	}

	// A wait consumes what it prints, so it must be able to be heard
	// before it takes anything (waitdeliver.go).
	if err := canDeliver(env); err != nil {
		return waitEnded, err
	}

	// Too old for the directory: every read would be refused, so the wait
	// ends at once and says how to update (floor.go).
	if stop := FloorStop(env); stop != nil {
		return waitEnded, stop
	}

	// A viewer has a cursor of its own on every follow before it reads.
	seatViewer(env)

	if _, err := waitSet(ctx, env, names); err != nil {
		return waitEnded, err
	}

	st, err := waitStore(env)
	if err != nil {
		return waitEnded, err
	}

	lifetime = inheritedLifetime(lifetime, time.Now())
	me := waitHost()
	if prev, ok := readWaitState(waitFile(env)); ok && !WaitTakeOver && waitHeld(waitDir(env)) {
		if other := servesElsewhere(prev, me); other != nil {
			return waitEnded, attachedTwiceError(other)
		}
	}

	since := inheritedSince(time.Now())
	token := fmt.Sprintf("%d-%d", os.Getpid(), since.UnixNano())
	if mode.rewake {
		token = rewakeClaimPrefix + token
	}
	lock, err := claimWait(ctx, env, token)
	if err != nil {
		return waitEnded, err
	}
	defer func() { lock.release() }()

	// A rewake hook whose session ended (the marker, or the SIGTERM that
	// SessionEnd sends after writing it) hands what is left in the
	// session's wake files over while it lets the session go (rewake.go
	// handOverEnded). Deferred after the release above, so it runs first.
	if mode.rewake && mode.ended != nil {
		defer func() {
			if errors.Is(err, errSessionEnded) || (ctx.Err() != nil && sessionEndedSince(env, mode.since)) {
				mode.ended(lock.release)
			}
		}()
	}

	// A rewake hook that started after the session's last SessionEnd and
	// now holds the session clears that marker: every older hook has let
	// the session go by now (the claim), and a stale marker can then never
	// matter to a later hook.
	if mode.rewake && !sessionEndedSince(env, mode.since) {
		_ = os.Remove(sessionEndedPath(env))
	}

	// A wake left by a waiter that ended before reading it is posts already off
	// this session's cursor: the loop below prints it. Only a stale failure goes.
	_ = os.Remove(failFile(env))

	// Conversations an earlier wait already reported unreadable are not
	// reported again while they stay unreadable, so re-arming after a
	// report does not wake the agent over and over.
	prev, _ := readWaitState(waitFile(env))
	state := WaitState{PID: os.Getpid(), StartedMs: time.Now().UnixMilli(), SinceNs: since.UnixNano(), Reported: prev.Reported, Names: names, Claude: OnClaude(), Host: me, WakeFiles: true, Rewake: mode.rewake, Identity: waiterIdentityOf(env)}
	record := func() { _ = recordWaiter(env, state) }
	record()

	// The doorbell: while it is ringing a post wakes this wait at once
	// instead of on the next poll. It is a signal only — the scan below
	// still does every delivery (doorbell.go).
	//
	// It belongs to the identity poller and to nobody else. Every session
	// on this machine shares one identity, and the poller lock is what
	// makes the outbound scan one per identity rather than one per
	// session; the rest are woken through the wake file. Ringing before
	// that lock is taken would open a tail per followed conversation in
	// every wait process - eight seats following six conversations is
	// forty-eight streams for six conversations' worth of rows, against a
	// per-identity cap they all share. That is incident-0001's shape with
	// a new transport.
	var bell <-chan struct{}
	stopBells := func() {}
	bellSet := "" // conversation ids the open tails cover; "" is none

	var poller *waitLock
	defer func() {
		stopBells()
		if poller != nil {
			poller.release()
		}
	}()

	var deadline <-chan time.Time
	var until time.Time
	if lifetime > 0 {
		until = time.Now().Add(lifetime)
		timer := time.NewTimer(lifetime)
		defer timer.Stop()
		deadline = timer.C
	}

	failures := 0                          // consecutive rounds in which every conversation failed
	failingSince := map[string]time.Time{} // first failure of each conversation's current streak
	failingBySession := map[string]map[string]time.Time{}
	failuresBySession := map[string]int{}
	reopened := false // the store was reopened after a 401 and has not read cleanly since
	var lastRound, graceUntil time.Time
	offlineN := 0
	bins := newBinaryWatch()
	sc := newScanner()
	ids := newIdentityStores()
	hb := newHeartbeat()
	var clock clockWatch // based on the first round's clock below
	for {
		// A rewake hook keeps the binary it started with: its stdin is
		// spent, so it cannot exec itself again, and the next turn's hook
		// starts the new file anyway.
		if ver, ok := bins.updated(); ok && !mode.rewake {
			// A new release: carry on in this process on the new file, so
			// the task the harness is waiting on stays the same one. The
			// exec drops this process's locks and tails with it; they are
			// let go first so nothing depends on that.
			// Each is let go once: the defers above run again on the way
			// out when the exec fails, and a bell closed twice panics.
			stopBells()
			stopBells = func() {}
			if poller != nil {
				poller.release()
				poller = nil
			}
			lock.release()
			err := reexecWait(bins.path, until, since)
			if err == nil {
				return waitEnded, nil // a test's stand-in: the real exec does not return
			}

			fmt.Fprintf(w, "parley was updated (%s → %s); run %s again to pick it up\n", fromVersion(), ver, rearm())
			return waitEnded, nil
		}
		now := waitNow().Round(0)
		// The lifetime timer runs on the monotonic clock, which stands
		// still while the machine sleeps; the harness's 2 h cap does not.
		// So the deadline is also read off the wall clock: a wait whose
		// machine slept through it ends on time instead of being killed
		// with nothing said.
		if !until.IsZero() && !now.Before(until.Round(0)) {
			deadline = expiredDeadline
		}
		if !lastRound.IsZero() && now.Sub(lastRound) >= WaitResumeGap {
			failures = 0
			for name := range failingSince {
				delete(failingSince, name)
			}
			failingBySession = map[string]map[string]time.Time{}
			failuresBySession = map[string]int{}
			graceUntil = now.Add(WaitResumeGrace)
			offlineN = 0
		}
		lastRound = now

		// The machine slept (laptop lid): the wall clock moved further than
		// the monotonic clock did. Every connection this process held is
		// dead from the balancer's side by now, so they are all dropped
		// before the scan below rather than each found dead in its turn,
		// the scan runs now rather than after any backoff, and the
		// doorbells are opened again on fresh connections.
		if !clock.wall.IsZero() && clock.gap(now) > 2*WaitPoll {
			resetConnections(st, "")
			stopBells()
			bell, stopBells, bellSet = nil, func() {}, ""
			offlineN = 0
		}
		clock.rebase(now)

		// The shell can exit under a running wait; from then on it is
		// consuming posts on behalf of nobody.
		if err := canDeliver(env); err != nil {
			return waitEnded, err
		}

		// `parley disarm` also stops the process; this covers a disarm
		// whose signal did not reach it.
		if mode.rewake && !rewakeArmed(env) {
			return waitEnded, nil
		}

		if mode.rewake && sessionEndedSince(env, mode.since) {
			return waitEnded, errSessionEnded
		}

		if claim := claimToAnswer(env, token); claim != "" {
			if replaced, err := lock.yield(ctx, env, claim); err != nil || replaced {
				return replacedOr(w, claim, mode, err)
			}
		}

		if err := take(env, w); err != nil {
			if errors.Is(err, errWakePrinted) {
				return waitDelivered, nil
			}

			return waitEnded, err
		}

		// A rewake hook is never the poller: the listener reads for it, so
		// a hook killed at its timeout takes no scan and no tail with it.
		if mode.rewake {
			ensureListener(env)
		} else if poller == nil {
			poller = tryIdentityLock(env)
		}

		// Only the poller rings, and it re-reads the switch each round so
		// `parley enable doorbell` reaches a wait that is already running.
		if poller != nil {
			bell, stopBells, bellSet = reconcileBells(ctx, env, st, bell, stopBells, bellSet)
		}

		touchPresence(env, waitPresenceState(env, time.Now()))

		busy := false
		if poller != nil {
			hb.tick(ctx, st)
			var done bool
			var err error
			done, busy, err = pollWaiters(ctx, env, &st, ids, &state, record, &failures, failingSince, failingBySession, failuresBySession, &reopened, graceUntil, sc, hb, w)
			if err != nil {
				return waitEnded, err
			}

			if done {
				return waitDelivered, nil
			}
		}

		// The delivery lock was held, so this round did not scan. If a
		// conversation still moved, do not sleep a full poll on top of that.
		if busy && cursorsMoved(ctx, env, st) {
			continue
		}

		delay := WaitPoll
		if state.UnreachableSinceMs != 0 && !WaitExitOnUnreachable {
			offlineN++
			shift := offlineN - 1
			if shift > 5 {
				shift = 5
			}
			delay = WaitPoll * time.Duration(1<<shift)
			if delay > WaitBackoffMax {
				delay = WaitBackoffMax
			}
		} else {
			offlineN = 0
		}

		out, err := waitIdle(ctx, env, token, lock, delay, lifetime, deadline, state.UnreachableSinceMs, bell, &clock, w, mode, take)
		if errors.Is(err, errWaitContinue) {
			continue
		}

		if errors.Is(err, errWakePrinted) {
			return waitDelivered, nil
		}

		return out, err
	}
}

var errWaitContinue = errors.New("wait: continue")

func tryIdentityLock(env Env) *waitLock {
	if err := os.MkdirAll(identityWaitDir(env), 0o700); err != nil {
		return nil
	}

	f, err := tryLock(identityLockPath(env))
	if err != nil {
		return nil
	}

	return &waitLock{path: identityLockPath(env), f: f}
}

func takeDelivery(env Env, w io.Writer) error {
	if b, err := os.ReadFile(failFile(env)); err == nil {
		_ = os.Remove(failFile(env))
		if msg := strings.TrimSpace(string(b)); msg != "" {
			return errors.New(msg)
		}
	}

	// What an older parley's poller kept in a viewer's seat is printed too
	// (viewer.go promoteKept).
	promoteKept(env)

	// Each wake file is taken by renaming it to a name of this take's own,
	// so two takers never print one file. What is taken is removed only
	// once it has been written out; a write that fails hands it back, and a
	// take that dies leaves it to the next wait (a duplicate when the write
	// had landed, never a loss).
	taken, buf := takeWake(env)
	if len(buf) == 0 {
		removeAll(taken)
		return nil
	}

	if _, err := w.Write(buf); err != nil {
		for _, p := range taken {
			letHeldGo(p, wakeTakenPrefix)
		}

		return fmt.Errorf("the posts could not be printed (%w); they are kept. No post is lost for this identity on this machine: it is either handled by a session here, or printed by the terminal at least once; a kill mid-print may repeat that post once, with the same id", err)
	}

	removeAll(taken)
	return errWakePrinted
}

// wakeSettle is how long an empty taken wake is left alone: an older
// parley appending to `wake` may still be writing to the file this take
// renamed.
const wakeSettle = 5 * time.Second

// heldStale is how long a held or taken copy whose holder still looks
// alive is left to it. Past it the pid is taken to be a reused one and the
// copy is adopted: a holder still printing then shows those posts twice.
const heldStale = 15 * time.Minute

// The wake files of one seat:
//
//	wake.q.<nanotime>.<pid>             one delivery, written whole (writeWake)
//	wake.held.<pid>.<n>                 a terminal read's copy while it prints (handled.go)
//	wake.taken.<pid>.<seq>.<file>       taken by a wait while it prints
//	wake.taking[.<n>], wake             an older parley's: taken, and appended to
const (
	wakeQueuedPrefix = "wake.q."
	wakeTakenPrefix  = "wake.taken."
)

var wakeTakeSeq atomic.Int64

// takeWake takes every wake file of this seat that is ready to print,
// oldest first: it renames each to a name of this take's own, and answers
// those names with their contents. A file another take got first, one it
// cannot read, an empty one young enough to still be written, and a held
// or taken copy whose holder is alive are left.
func takeWake(env Env) ([]string, []byte) {
	taken, buf := takeWakeIn(waitDir(env))
	// A viewer also prints what a gone viewer, or the old terminal seat,
	// left unprinted: nobody else will (viewer.go orphanSeats).
	for _, dir := range orphanSeats(env) {
		t, b := takeWakeIn(dir)
		taken, buf = append(taken, t...), append(buf, b...)
	}

	// Wake files hold finished lines, sometimes for days. Every route that
	// prints them comes here, so the age of a mark is judged when it is
	// printed, not when it was made (verified.go, checkMarks).
	return taken, []byte(newMarkAuth(env).checkMarks(string(buf), judgeNow()))
}

// takeWakeIn is takeWake for one seat's directory.
func takeWakeIn(dir string) ([]string, []byte) {
	legacy := filepath.Join(dir, "wake")
	_ = os.Rename(legacy, fmt.Sprintf("%s.taking.%020d", legacy, time.Now().UnixNano()))

	// Listed, not globbed: a data directory or session id may hold glob
	// characters ([, *, ?), and a glob would then match nothing.
	entries, _ := os.ReadDir(dir)
	type cand struct{ name, order string }
	var cands []cand
	for _, e := range entries {
		name := e.Name()
		if !wakeReady(e) {
			continue
		}

		cands = append(cands, cand{name: name, order: wakeOrder(name)})
	}

	sort.SliceStable(cands, func(i, j int) bool { return cands[i].order < cands[j].order })
	var taken []string
	var buf []byte
	for _, c := range cands {
		src := filepath.Join(dir, c.name)
		dst := filepath.Join(dir, fmt.Sprintf("%s%d.%06d.%s", wakeTakenPrefix, os.Getpid(), wakeTakeSeq.Add(1), c.order))
		if os.Rename(src, dst) != nil {
			continue // another take has it
		}

		b, err := os.ReadFile(dst)
		if err != nil {
			_ = os.Rename(dst, src)
			continue
		}

		taken = append(taken, dst)
		buf = append(buf, b...)
	}

	return taken, buf
}

// wakeReady says a seat's file e is a wake to take now.
func wakeReady(e os.DirEntry) bool {
	name := e.Name()
	fi, err := e.Info()
	if err != nil || fi.IsDir() {
		return false
	}

	young := time.Since(fi.ModTime()) < heldStale
	switch {
	case strings.HasPrefix(name, wakeQueuedPrefix):
		return true
	case strings.HasPrefix(name, "wake.taking"):
		return fi.Size() > 0 || time.Since(fi.ModTime()) >= wakeSettle
	case strings.HasPrefix(name, heldWakePrefix):
		return heldAdoptable(strings.TrimPrefix(name, heldWakePrefix)) || !young
	case strings.HasPrefix(name, wakeTakenPrefix):
		return heldAdoptable(strings.TrimPrefix(name, wakeTakenPrefix)) || !young
	}

	return false
}

// wakeOrder sorts what an older parley left first, then held copies, then
// deliveries, each by name (their names carry the time). A taken file keeps
// the order of the file it was.
func wakeOrder(name string) string {
	if strings.HasPrefix(name, wakeTakenPrefix) {
		rest := strings.TrimPrefix(name, wakeTakenPrefix)
		if parts := strings.SplitN(rest, ".", 3); len(parts) == 3 {
			return parts[2]
		}
	}

	switch {
	case strings.HasPrefix(name, "wake.taking"):
		return "0" + name
	case strings.HasPrefix(name, heldWakePrefix):
		return "1" + name
	default:
		return "2" + name
	}
}

func removeAll(paths []string) {
	for _, p := range paths {
		_ = os.Remove(p)
	}
}

// handWake gives a served seat its delivery: as a file of its own when its
// wait takes those, or appended to `wake` for the wait of an older parley
// (WaitState.WakeFiles), which reads nothing else.
func handWake(wt *waitSession, body string) error {
	if wt.state.WakeFiles {
		return writeWake(wt.env, body)
	}

	return appendLegacyWake(wt.env, body)
}

// writeWake hands a seat one delivery as a file of its own, written whole
// through a temporary name: a take never sees half of it, and two pollers
// never interleave in one file.
func writeWake(env Env, body string) error {
	if err := os.MkdirAll(waitDir(env), 0o700); err != nil {
		return err
	}

	path := filepath.Join(waitDir(env), fmt.Sprintf("%s%020d.%d", wakeQueuedPrefix, time.Now().UnixNano(), os.Getpid()))
	tmp := filepath.Join(waitDir(env), ".wake.tmp"+strconv.Itoa(os.Getpid()))
	if err := writeFile(tmp, []byte(body), 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	return nil
}

// appendLegacyWake is how an older parley hands a wake: appended to the
// seat's `wake` file.
func appendLegacyWake(env Env, body string) error {
	if err := os.MkdirAll(waitDir(env), 0o700); err != nil {
		return err
	}

	f, err := os.OpenFile(wakeFile(env), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	_, err = f.WriteString(body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}

	return err
}

var errWakePrinted = errors.New("wait: printed")

// expiredDeadline is a deadline that has already passed.
var expiredDeadline = func() <-chan time.Time {
	ch := make(chan time.Time)
	close(ch)
	return ch
}()

func waitIdle(ctx context.Context, env Env, token string, lock *waitLock, delay, lifetime time.Duration, deadline <-chan time.Time, unreachableSince int64, bell <-chan struct{}, clock *clockWatch, w io.Writer, mode waitMode, take func(Env, io.Writer) error) (waitOutcome, error) {
	if delay <= 0 {
		delay = WaitPoll
	}
	next := time.After(delay)
	checkEvery := WaitPoll
	if checkEvery > 500*time.Millisecond {
		checkEvery = 500 * time.Millisecond
	}

	check := time.NewTicker(checkEvery)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return waitEnded, ctx.Err()
		case <-deadline:
			// A rewake hook ends quietly before Claude Code's timeout: exit 0
			// wakes nobody, and nothing was taken (rewake.go).
			if mode.rewake {
				return waitEnded, nil
			}

			if unreachableSince != 0 {
				ago := time.Since(time.UnixMilli(unreachableSince)).Round(time.Second)
				if ago < time.Second {
					ago = time.Second
				}
				fmt.Fprintf(w, "armed, but the directory has been unreachable for %s; nothing has been read since; posts will arrive when it is back. Run %s in the background again to keep listening.\n", ago, rearm())
				return waitEnded, nil
			}
			if hookListens(env) {
				fmt.Fprintf(w, "still listening after %s, no new posts. parley's hook listens for this session from the end of this turn; do not start `parley wait` again.\n", lifetime)
				return waitEnded, nil
			}

			fmt.Fprintf(w, "still listening after %s, no new posts. Run %s in the background again to keep listening.\n", lifetime, rearm())
			return waitEnded, nil
		case <-next:
			return waitEnded, errWaitContinue
		case _, open := <-bell:
			// A post landed: scan now rather than sleeping out the poll.
			// A closed bell means the tails have stopped, and the poll is
			// what covers this wait from here — bell is nil on a nil
			// channel receive, so a closed one stops being selected.
			if !open {
				bell = nil
				continue
			}

			return waitEnded, errWaitContinue
		case <-check.C:
			if claim := claimToAnswer(env, token); claim != "" {
				if replaced, err := lock.yield(ctx, env, claim); err != nil || replaced {
					return replacedOr(w, claim, mode, err)
				}
			}

			if err := take(env, w); err != nil {
				return waitEnded, err
			}

			// The machine slept through this sleep: scan now, and let the
			// round see the jump (Wait drops the connections).
			if clock != nil && !clock.wall.IsZero() && clock.gap(waitNow().Round(0)) > 2*WaitPoll {
				return waitEnded, errWaitContinue
			}
		}
	}
}

// clockWatch tells a machine that slept from a round that was slow. The
// wall clock (waitNow) keeps moving while the machine sleeps; the
// monotonic clock, which time.Since reads, does not. So the difference
// between what the two say has passed since the last rebase is the time
// the machine was asleep, and a round that merely took long shows none.
// The zero value has no base yet; the first rebase gives it one.
type clockWatch struct {
	wall time.Time
	mono time.Time
}

// gap answers how much further the wall clock moved than the monotonic
// clock did since the last rebase. now is waitNow, wall clock only.
func (c *clockWatch) gap(now time.Time) time.Duration {
	return now.Sub(c.wall) - time.Since(c.mono)
}

func (c *clockWatch) rebase(now time.Time) {
	c.wall, c.mono = now, time.Now()
}

// pulse is what the poller asks of a store whose connections can die
// under it: to drop them, and to make sure of the hosts it reads from.
// The statefs store is one (pkg/store/statefs/heartbeat.go); the file
// store has no connections and is asked nothing.
type pulse interface {
	// Beat answers, for each member host the store reads from, whether it
	// is there: heard from within every, or it answered a beat under
	// deadline. A miss drops the host's idle connections.
	Beat(ctx context.Context, every, deadline time.Duration) map[string]bool
	// Reset drops the idle connections to host; "" drops them all.
	Reset(host string)
}

func resetConnections(st store.Store, host string) {
	if p, ok := st.(pulse); ok {
		p.Reset(host)
	}
}

// heartbeat is the poller's count of member hosts that stopped answering.
// A beat runs beside the round, never in it: a host that is down costs
// the beat its deadline and the round nothing. Its answer is taken by the
// next tick, and a host missed twice running is what `parley status`
// shows as reconnecting.
type heartbeat struct {
	misses  map[string]int
	answers chan map[string]bool // the beat that is running; nil when none is
}

func newHeartbeat() *heartbeat {
	return &heartbeat{misses: map[string]int{}}
}

// tick takes the answer of the beat that was running, once it is done,
// and starts the next one. It never waits.
func (h *heartbeat) tick(ctx context.Context, st store.Store) {
	if h.answers != nil {
		select {
		case out := <-h.answers:
			h.answers = nil
			for host, ok := range out {
				if ok {
					delete(h.misses, host)
				} else {
					h.misses[host]++
				}
			}

			for host := range h.misses {
				if _, known := out[host]; !known {
					delete(h.misses, host)
				}
			}
		default:
			return // still beating
		}
	}

	p, ok := st.(pulse)
	if !ok {
		return
	}

	ch := make(chan map[string]bool, 1)
	h.answers = ch
	go func() { ch <- p.Beat(ctx, WaitBeatEvery, WaitBeatDeadline) }()
}

// reconnecting lists the hosts missed twice running, for `parley status`.
func (h *heartbeat) reconnecting() []string {
	var out []string
	for host, n := range h.misses {
		if n >= 2 {
			out = append(out, host)
		}
	}

	sort.Strings(out)
	return out
}

// printWake writes the delivery, and answers whether the writing worked:
// a wait only forgets its held copy when the posts actually landed.
func printWake(ctx context.Context, env Env, w io.Writer, wake []pendingPost) error {
	return printScreened(env, w, wake, screenPosts(ctx, env, wake))
}

// printScreened is printWake with the screen's flags already known, so a
// wake written under the handled lock runs no screen there.
func printScreened(env Env, w io.Writer, wake []pendingPost, flags []string) error {
	return printScreenedAs(env, w, wake, flags, false)
}

// printScreenedAs is printScreened for text that is shown at once (stored
// false: the proof of a mark is taken out) or kept as finished lines in a
// wake file (stored true: the proof stays, and takeWake takes it out when
// the file is printed).
func printScreenedAs(env Env, w io.Writer, wake []pendingPost, flags []string, stored bool) error {
	var first error
	note := func(_ int, err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	judge := newPostJudge(env)
	auth, now := newMarkAuth(env), judgeNow()
	for i, it := range wake {
		if flags[i] != "" {
			note(fmt.Fprintln(w, flags[i]))
		}

		line := renderPostLine(postLine{Form: formWake, Channel: it.sub.Shown(), Work: it.work, Judge: judge, Event: it.e, Pos: it.pos})
		if !stored {
			line = auth.checkMarks(line, now)
		}

		note(fmt.Fprintln(w, line))
	}

	note(fmt.Fprint(w, wakeTrailer(env, len(wake))))
	return first
}

// wakeTrailer is the line a seat's delivery of n posts ends with.
func wakeTrailer(env Env, n int) string {
	if seatRewake(env) || hookListens(env) {
		return fmt.Sprintf("%d new posts. Handle them; parley's hook keeps listening for this session (no `parley wait` needed).\n", n)
	}

	return fmt.Sprintf("%d new posts. Handle them, then run %s in the background again.\n", n, rearmFor(seatOnClaude(env)))
}

func formatWake(env Env, wake []pendingPost) string {
	var b strings.Builder
	_ = printScreenedAs(env, &b, wake, screenPosts(context.Background(), env, wake), true)
	return b.String()
}

// formatScreened is formatWake with flags known before the lock (key: a
// post's conversation id and position).
func formatScreened(env Env, wake []pendingPost, flags map[string]string) string {
	f := make([]string, len(wake))
	for i, it := range wake {
		f[i] = flags[postKey(it)]
	}

	var b strings.Builder
	_ = printScreenedAs(env, &b, wake, f, true)
	return b.String()
}

// postKey names one post of one conversation, for what is worked out about
// it before the handled lock is taken.
func postKey(it pendingPost) string { return it.sub.ID + "@" + strconv.FormatInt(it.pos, 10) }

type nsRow struct {
	e   event.Event
	pos int64
}

type waitSession struct {
	sid   string
	env   Env
	state WaitState
	subs  []Subscription
	items []pendingPost
	fail  map[string]error
	slow  map[string]bool // conversations whose read had not come back when the round was taken
	ran   bool
	heads map[string]int64 // namespace name -> cursor to save after the wake is on disk
	// release lets go of the machine's handled lock (handled.go), held
	// from reading this waiter's cursors to saving them; it is called
	// before any print, and may be called again.
	release func()
	// Worked out before the handled lock (prepare): gate verdicts and
	// screen flags by postKey, since a gate or a screen may take seconds.
	verdicts map[string]Verdict
	flags    map[string]string
	// From under the lock: each conversation's cursor when it was read
	// again, and the rows past it this waiter dropped (handled.go).
	prev  map[string]int64
	drops map[string][]int64
	// A terminal's: posts it left to sessions this round, and earlier
	// ones it settled (handled.go, recordLeft).
	left    map[string][]leftPost
	settled map[string]map[int64]bool
}

func (wt *waitSession) letGo() {
	if wt.release != nil {
		wt.release()
	}
}

// read is the conversations this round actually read: not the slow ones,
// which it has nothing to say about yet.
func (wt *waitSession) read() []Subscription {
	if len(wt.slow) == 0 {
		return wt.subs
	}

	out := make([]Subscription, 0, len(wt.subs))
	for _, s := range wt.subs {
		if !wt.slow[s.Name] {
			out = append(out, s)
		}
	}

	return out
}

func pollWaiters(ctx context.Context, env Env, st *store.Store, ids *identityStores, self *WaitState, record func(), failures *int, failingSince map[string]time.Time, failingBySession map[string]map[string]time.Time, failuresBySession map[string]int, reopened *bool, graceUntil time.Time, sc *scanner, hb *heartbeat, w io.Writer) (done, busy bool, err error) {
	idState := WaitState{PID: os.Getpid(), StartedMs: self.StartedMs, LastOkMs: time.Now().UnixMilli(), Reconnecting: hb.reconnecting()}
	_ = writeJSONFile(identityWaitFile(env), idState)

	mine := sessionIDOf(env)
	waiters, err := collectWaiters(ctx, env, mine)
	if err != nil {
		return true, false, err
	}

	// Sessions first: what a session here handles this round moves the
	// machine record, which is the terminal's cursor, so the terminal's
	// turn (it reads that cursor again) skips it rather than printing a
	// post a session already handled.
	sort.SliceStable(waiters, func(i, j int) bool {
		return waiters[i].env.Session != "" && waiters[j].env.Session == ""
	})

	groups := map[string]*nsGroup{}
	for i := range waiters {
		wt := &waiters[i]
		wt.fail = map[string]error{}
		wt.slow = map[string]bool{}
		ident := identityKey(wt.env)
		gst, gerr := ids.forEnv(env, *st, wt.env)
		for _, s := range wt.subs {
			if gerr != nil {
				wt.fail[s.Name] = gerr // this identity's store would not open
				continue
			}

			if cur, ok := ownCursor(wt.env, s.Name); ok {
				s.Cursor = cur
			}

			// The terminal reads back to the posts it left to sessions,
			// to look at them again (handled.go).
			from := s.Cursor
			if wt.env.Session == "" {
				for pos := range leftPositions(wt.env, s) {
					from = min(from, pos-1)
				}
			}

			key := groupKey(ident, s.ID)
			g := groups[key]
			if g == nil {
				g = &nsGroup{id: s.ID, name: s.Name, from: from, subs: map[string]Subscription{}, ident: ident}
				if ident != identityKey(env) || *st == nil {
					g.st, g.env = gst, wt.env
				}
				groups[key] = g
			} else if from < g.from {
				g.from = from
			}

			g.subs[wt.sid] = s
		}
	}

	scans, scanErr, folds, pending, froms := sc.round(ctx, env, *st, groups, WaitPoll)

	sweepSeats(env)

	// Who a post can be left to (handled.go): only a terminal leaves posts,
	// so the sessions are looked at once a round, and only when one waits.
	var seats []localSeat
	for _, wt := range waiters {
		if wt.env.Session == "" {
			seats = localSeats(env)
			break
		}
	}

	retrying := map[string]bool{}
	unauth := false
	for _, err := range scanErr {
		if errors.Is(err, store.ErrUnauthenticated) {
			unauth = true
		}
	}

	if unauth && !*reopened {
		base := false // the round's own store was refused
		for key, err := range scanErr {
			if errors.Is(err, store.ErrUnauthenticated) {
				if g := groups[key]; g != nil {
					retrying[g.name] = true
					ids.drop(g.ident) // reopened with a fresh credential next round
					base = base || g.st == nil
				}
			}
		}

		if base {
			fresh, err := waitStore(env)
			if err != nil {
				return true, false, err
			}

			*st = fresh
		}

		*reopened = true
	} else if *reopened && !unauth {
		*reopened = false
	}

	for i := range waiters {
		wt := &waiters[i]
		if roundPause != nil && wt.sid != mine {
			rows := 0
			for _, s := range wt.subs {
				rows += len(scans[groupKey(identityKey(wt.env), s.ID)])
			}

			roundPause(wt.sid, rows)
		}

		unlock, ok := lockDelivery(wt.env)
		if !ok {
			busy = true
			continue
		}

		// The gates and the screen run first, on the rows as this round
		// read them, outside the handled lock: they may take seconds.
		wt.prepare(ctx, scans, folds, pending, seats)

		// What this waiter takes is decided under the handled lock, so a
		// hook delivering the same rows in another process cannot decide
		// at the same moment (handled.go). Not had in time: this waiter
		// takes nothing this round.
		release, ok := lockHandled(ctx, env)
		if !ok {
			unlock()
			busy = true
			continue
		}

		wt.release = release
		wt.ran = true
		wt.heads, wt.prev, wt.drops = map[string]int64{}, map[string]int64{}, map[string][]int64{}
		wt.left, wt.settled = map[string][]leftPost{}, map[string]map[int64]bool{}
		for _, s := range wt.subs {
			if cur, ok := ownCursor(wt.env, s.Name); ok {
				s.Cursor = cur
			}

			// Still being read, or read from past this waiter's cursor by
			// a read an earlier round began: neither rows nor a verdict
			// this round, and the cursor stays where it is. The next round
			// reads from the furthest behind again.
			key := groupKey(identityKey(wt.env), s.ID)
			if _, read := groups[key]; !read {
				continue // its identity's store did not open: failed above
			}

			if pending[key] || froms[key] > s.Cursor {
				wt.slow[s.Name] = true
				continue
			}

			if err, failed := scanErr[key]; failed {
				wt.fail[s.Name] = err
			}

			f := fanoutFor(wt.env, s, scans[key], folds[key], seats, true)
			wt.items = append(wt.items, f.items...)
			wt.heads[s.Name], wt.prev[s.Name], wt.drops[s.Name] = f.head, s.Cursor, f.drops
			wt.left[s.Name], wt.settled[s.Name] = f.left, f.settled
		}

		now := waitNow().Round(0)
		done, err := finishWaiter(ctx, mine, wt, self, record, failures, failingSince, failingBySession, failuresBySession, retrying, now, graceUntil, w)
		release()
		unlock()
		if done || err != nil {
			return done, busy, err
		}
	}

	return false, busy, nil
}

// prepare works out, before the handled lock, what can take seconds: the
// gates' verdicts and the screen's flags for the rows this round read past
// the waiter's cursor. Under the lock the waiter takes a subset of these
// (the cursor only moves forward, claims only grow).
func (wt *waitSession) prepare(ctx context.Context, scans map[string][]nsRow, folds map[string]*workLog, pending map[string]bool, seats []localSeat) {
	var pre []pendingPost
	for _, s := range wt.subs {
		key := groupKey(identityKey(wt.env), s.ID)
		if pending[key] {
			continue
		}

		if cur, ok := ownCursor(wt.env, s.Name); ok {
			s.Cursor = cur
		}

		pre = append(pre, fanoutFor(wt.env, s, scans[key], folds[key], seats, false).items...)
	}

	wt.verdicts, wt.flags = map[string]Verdict{}, map[string]string{}
	if len(pre) == 0 {
		return
	}

	if contextPath(wt.env) != "" {
		for i, v := range applyGates(ctx, wt.env, authorOf(wt.env), pre) {
			wt.verdicts[postKey(pre[i])] = v
		}
	}

	for i, f := range screenPosts(ctx, wt.env, pre) {
		wt.flags[postKey(pre[i])] = f
	}
}

// split sorts the waiter's rows by the verdicts prepare worked out: woken,
// kept for the next prompt, or dropped (display, ignore). A terminal has
// no gates and nowhere to keep a post: everything wakes it. A row prepare
// did not see gets the free rules' verdict, with no gate run under the lock.
func (wt *waitSession) split() (wake, kept, dropped []pendingPost) {
	if contextPath(wt.env) == "" {
		return wt.items, nil, nil
	}

	for _, it := range wt.items {
		v, ok := wt.verdicts[postKey(it)]
		if !ok {
			v = VerdictContext
			if it.hold {
				v = VerdictReact
			}
		}

		switch v {
		case VerdictReact:
			wake = append(wake, it)
		case VerdictContext:
			kept = append(kept, it)
		default:
			dropped = append(dropped, it)
		}
	}

	return wake, kept, dropped
}

func (wt *waitSession) screenFlags(wake []pendingPost) []string {
	out := make([]string, len(wake))
	for i, it := range wake {
		out[i] = wt.flags[postKey(it)]
	}

	return out
}

// nsGroup is one conversation scanned once for every waiter that follows it
// as one identity. Waiters acting as different identities read the same
// conversation in separate groups, each with its own credentials: what one
// identity may read is never handed to a session acting as another.
type nsGroup struct {
	id, name string
	from     int64
	subs     map[string]Subscription // sid -> this waiter's sub
	ident    string                  // identityKey of the waiters in it
	st       store.Store             // their store; nil: the round's store
	env      Env                     // an env acting as that identity (when st is set)
}

// scanner is the round's reads, kept across rounds. Every conversation in
// a round is read at once, up to scanParallel at a time — one after
// another, nine conversations on this machine made a doorbell wake wait
// on the slowest sum instead of the slowest wave — and each read is under
// its own deadline. A round takes what has come back within its budget;
// a read that has not is left running, not waited for, and the round
// that finds it done takes its rows. So one stuck conversation, a member
// that hangs, delays nobody else's delivery past the budget, and a slow
// one is delivered a round late rather than read again from the start.
// Rows inside one conversation stay in position order, because one read
// fills that conversation, and the cursors move only when rows are
// delivered, exactly as before.
type scanner struct {
	mu   sync.Mutex
	runs map[string]*scanRun // by conversation id: running, or done and not yet taken
	sem  chan struct{}
}

type scanRun struct {
	done chan struct{}
	from int64 // where the read began: rows before it are not in it
	rows []nsRow
	err  error
	fold *workLog
}

func newScanner() *scanner {
	return &scanner{runs: map[string]*scanRun{}, sem: make(chan struct{}, scanParallel)}
}

// round starts a read for every conversation not already being read,
// waits up to budget for them, and answers the ones that are done — this
// round's or an earlier one's — with the rest in pending.
// froms answers where each answered read began: a read that outlived an
// earlier round began at that round's furthest-behind cursor, and a waiter
// further behind than that is not covered by it (pollWaiters).
func (sc *scanner) round(ctx context.Context, env Env, st store.Store, groups map[string]*nsGroup, budget time.Duration) (scans map[string][]nsRow, scanErr map[string]error, folds map[string]*workLog, pending map[string]bool, froms map[string]int64) {
	scans, scanErr, folds, pending, froms = map[string][]nsRow{}, map[string]error{}, map[string]*workLog{}, map[string]bool{}, map[string]int64{}

	sc.mu.Lock()
	runs := make(map[string]*scanRun, len(groups))
	for key, g := range groups {
		run := sc.runs[key]
		if run == nil {
			run = &scanRun{done: make(chan struct{}), from: g.from}
			sc.runs[key] = run
			gst, genv := st, env
			if g.st != nil {
				gst, genv = g.st, g.env
			}

			go sc.read(ctx, genv, gst, g.id, g.from, run)
		}

		runs[key] = run
	}

	// A conversation nobody follows any more is not kept once it is done.
	for id, run := range sc.runs {
		if _, wanted := groups[id]; !wanted {
			select {
			case <-run.done:
				delete(sc.runs, id)
			default:
			}
		}
	}
	sc.mu.Unlock()

	timer := time.NewTimer(budget)
	defer timer.Stop()
	late := false
	for id, run := range runs {
		if !late {
			select {
			case <-run.done:
			case <-timer.C:
				late = true
			}
		}

		select {
		case <-run.done:
			if run.err != nil {
				scanErr[id] = run.err
			}
			scans[id] = run.rows
			froms[id] = run.from
			if run.fold != nil {
				folds[id] = run.fold
			}

			sc.mu.Lock()
			delete(sc.runs, id)
			sc.mu.Unlock()
		default:
			pending[id] = true
		}
	}

	return scans, scanErr, folds, pending, froms
}

// read is one conversation's read, under its own deadline.
func (sc *scanner) read(ctx context.Context, env Env, st store.Store, id string, from int64, run *scanRun) {
	defer close(run.done)
	sc.sem <- struct{}{}
	defer func() { <-sc.sem }()

	rctx, cancel := context.WithTimeout(ctx, scanReadTimeout)
	defer cancel()
	run.rows, run.err = scanNamespace(rctx, st, id, from)
	hasWork := false
	for _, r := range run.rows {
		hasWork = hasWork || needsFold(r.e)
	}

	if hasWork {
		markCtx, cancelMarks := context.WithTimeout(ctx, workFoldTimeout)
		defer cancelMarks()
		if l, err := readWork(markCtx, env, st, id); err == nil {
			run.fold = l
		}
	}
}

// cursorsMoved reports whether any followed conversation's head is past
// this session's cursor. It does not take the delivery lock, so a waiter
// that lost the lock can still see that a post landed.
func cursorsMoved(ctx context.Context, env Env, st store.Store) bool {
	if st == nil {
		return false
	}
	for _, s := range Subscriptions(env) {
		cur := s.Cursor
		if saved, ok := ownCursor(env, s.Name); ok {
			cur = saved
		}
		head, err := st.Head(ctx, s.ID)
		if err != nil {
			continue
		}
		if int64(head) > cur {
			return true
		}
	}
	return false
}

func collectWaiters(ctx context.Context, env Env, mine string) ([]waitSession, error) {
	var out []waitSession
	for _, sid := range waiterSessions(env) {
		senv := envForSession(env, sid)
		prev, _ := readWaitState(waitFile(senv))

		// A wait takes its lock before it records who it acts as (runWait).
		// Until then its file is missing, or an ended wait's: it is served
		// from the next round on, never as the poller's identity. One thing
		// is left: an ended wait's record counts while that process still
		// exits, or when another program has its number by now. The session
		// is then read for one round as the identity it had before.
		if sid != mine && (prev.PID == 0 || !processAlive(prev.PID)) {
			continue
		}

		if prev.PID == 0 {
			prev.PID = os.Getpid()
			prev.StartedMs = time.Now().UnixMilli()
		}

		// Each waiter is read for, and addressed, as the identity it acts
		// as (its own wait recorded it), not as the poller's.
		if sid != mine {
			senv = prev.Identity.apply(senv)
		}

		// A viewer has a cursor of its own on a conversation the machine
		// began to follow after it started, from the first round that sees
		// it: an unseated one would read from wherever the backstop has
		// drifted to by each round (viewer.go seatViewer).
		seatViewer(senv)

		subs, err := waitSet(ctx, senv, prev.Names)
		if err != nil {
			if sid == mine {
				return nil, err
			}

			_ = os.WriteFile(failFile(senv), []byte(err.Error()), 0o600)
			continue
		}

		out = append(out, waitSession{sid: sid, env: senv, state: prev, subs: subs})
	}

	return out, nil
}

func scanNamespace(ctx context.Context, st store.Store, id string, from int64) ([]nsRow, error) {
	var rows []nsRow
	pos := from
	for e, err := range conversation.Attach(st, id).Scan(ctx, store.Position(from), 0) {
		if err != nil {
			if errors.Is(err, event.ErrBadRow) {
				pos++
				fmt.Fprintf(os.Stderr, "parley: skipped a row that will not decode in %s at %d: %v\n", id, pos, err)
				continue
			}

			return rows, err
		}

		pos++
		rows = append(rows, nsRow{e: e, pos: pos})
	}

	return rows, nil
}

// fanout is what one reader takes of one conversation's rows this round.
type fanout struct {
	items   []pendingPost
	head    int64          // the position that passes every row read
	drops   []int64        // rows read and not shown (a digest's chatter): not handled
	left    []leftPost     // a terminal's: posts it leaves to a session here
	settled map[int64]bool // a terminal's: posts left earlier it is done with
}

// fanoutRows is fanoutFor without a terminal's left posts.
func fanoutRows(env Env, s Subscription, rows []nsRow, fold *workLog, seats []localSeat) ([]pendingPost, int64, []int64) {
	f := fanoutFor(env, s, rows, fold, seats, false)
	return f.items, f.head, f.drops
}

// fanoutFor answers the rows past s's cursor this reader takes, the
// position that passes them all, and the rows it dropped (handled.go). It
// skips what the other side here claimed. A terminal leaves a post
// addressed to a live session here that follows this conversation and has
// not read it (terminalLeaves); with recheck it looks again at the posts it
// left before, behind its cursor, and takes one whose session no longer
// will read it. Read the claims under the handled lock for what is taken;
// prepare reads them without it, for a first look.
func fanoutFor(env Env, s Subscription, rows []nsRow, fold *workLog, seats []localSeat, recheck bool) fanout {
	me := authorOf(env)
	f := fanout{head: s.Cursor, settled: map[int64]bool{}}
	claimed := othersClaimed(env, s)
	var left map[int64]string
	if env.Session == "" && recheck {
		left = leftPositions(env, s)
	}

	for _, r := range rows {
		sid, wasLeft := left[r.pos]
		if r.pos <= s.Cursor && !wasLeft {
			continue
		}

		if r.pos > f.head {
			f.head = r.pos
		}

		if wasLeft {
			if st, ok := readSession(envForSession(env, sid), s.Name); ok && st.Cursor >= r.pos {
				f.settled[r.pos] = true // its session read it
				continue
			}
		}

		if held, by := claimed.holds(r.pos); held {
			switch {
			case by == "":
				f.settled[r.pos] = wasLeft // a session here handled it
			case !wasLeft:
				// Held only because its session is live: look again once
				// it is not (handled.go).
				f.left = append(f.left, leftPost{Pos: r.pos, Sid: by})
			}

			continue
		}

		if env.Session == "" {
			if to, leave := terminalLeaves(env, s, r.e, r.pos, seats); leave {
				if !wasLeft {
					f.left = append(f.left, leftPost{Pos: r.pos, Sid: to})
				}

				continue
			}

			if wasLeft {
				f.settled[r.pos] = true // taken now: its session will not read it
			}
		}

		mine := addressesAny(r.e, me, s.Participant, env.Session)
		if s.Mode == "digest" && !digestKeeps(r.e, mine) && !foldDecides(r.e) {
			f.drops = append(f.drops, r.pos)
			continue
		}

		if fromMe(env, me, r.e) {
			continue
		}

		f.items = append(f.items, pendingPost{sub: s, e: r.e, pos: r.pos, mine: mine})
	}

	f.items, f.drops = keepReplies(f.items, f.drops, fold, s, env.Session)
	for i := range f.items {
		f.items[i].judge(fold)
	}

	sort.SliceStable(f.items, func(i, j int) bool { return f.items[i].mine && !f.items[j].mine })
	return f
}

// keepReplies is markReplies, adding the rows it drops to drops.
func keepReplies(items []pendingPost, drops []int64, fold *workLog, s Subscription, session string) ([]pendingPost, []int64) {
	before := make([]int64, len(items))
	for i, it := range items {
		before[i] = it.pos
	}

	items = markReplies(items, fold, s, session)
	kept := make(map[int64]bool, len(items))
	for _, it := range items {
		kept[it.pos] = true
	}

	for _, p := range before {
		if !kept[p] {
			drops = append(drops, p)
		}
	}

	return items, drops
}

func finishWaiter(ctx context.Context, mine string, wt *waitSession, self *WaitState, record func(), failures *int, failingSince map[string]time.Time, failingBySession map[string]map[string]time.Time, failuresBySession map[string]int, retrying map[string]bool, now, graceUntil time.Time, w io.Writer) (bool, error) {
	prev := wt.state
	read := wt.read()
	allFailed := wt.ran && len(wt.fail) == len(read) && len(read) > 0
	since := failingSince
	failN := failures
	if wt.sid != mine {
		if failingBySession[wt.sid] == nil {
			failingBySession[wt.sid] = map[string]time.Time{}
		}

		since = failingBySession[wt.sid]
		n := failuresBySession[wt.sid]
		failN = &n
	}

	offline := allFailed && allTransientUnreachable(wt.env, wt.fail)
	inGrace := !graceUntil.IsZero() && now.Before(graceUntil)
	switch {
	case !wt.ran:
		prev.LastError = "delivery lock busy: another delivery for this session is running"
	case len(read) == 0 && len(wt.subs) > 0:
		// Every conversation is still being read: nothing to judge yet.
	case allFailed:
		if !inGrace && (WaitExitOnUnreachable || !offline) {
			*failN++
		}
		prev.LastError = describeFailures(wt.fail)
		if offline {
			if prev.UnreachableSinceMs == 0 {
				prev.UnreachableSinceMs = now.UnixMilli()
			}
		} else {
			prev.UnreachableSinceMs = 0
		}
	default:
		*failN = 0
		prev.LastOkMs = now.UnixMilli()
		prev.LastError = describeFailures(wt.fail)
		prev.UnreachableSinceMs = 0
	}

	if wt.ran {
		for name := range since {
			if _, still := wt.fail[name]; !still && !wt.slow[name] {
				delete(since, name)
			}
		}

		for name := range wt.fail {
			if since[name].IsZero() {
				since[name] = now
			}
		}

		prev.Reported = stillFailing(prev.Reported, read, wt.fail)
		prev.Unreadable = describeEach(wt.fail)
	}

	// A waiter this poller serves is looked at again here, under its
	// delivery lock and the handled lock: the round listed it (collect-
	// Waiters) up to a poll ago. One that has gone since (its wait lock is
	// free) or whose session ended after it started (SessionEnd's marker)
	// takes nothing: no claim, no copy, no cursor moved. The posts stay
	// behind its cursor and are no session's claim, so they are not lost.
	// An ending rewake hook takes this delivery lock before it lets its
	// wait lock go (rewake.go handOverEnded), so no round after that can
	// hand it a post; what a round before it handed over, it hands on.
	if wt.sid != mine && wt.ran {
		if servedWaiterGone(wt) {
			wt.items, wt.heads = nil, nil
		} else if rechecked != nil && len(wt.items) > 0 {
			rechecked(wt.sid)
		}
	}

	if len(wt.items) > 0 {
		wake, kept, dropped := wt.split()
		for _, it := range dropped {
			// Not handled here: the terminal may still print it.
			wt.drops[it.sub.Name] = append(wt.drops[it.sub.Name], it.pos)
		}

		// Claim first: what this waiter is handed, the other side here
		// does not take (handled.go). A claim that cannot be written takes
		// nothing and moves nothing.
		if err := claimHandled(wt.env, append(append([]pendingPost{}, wake...), kept...)); err != nil {
			logLine(wt.env, "claim", err.Error())
			wt.heads = nil
			if wt.sid == mine {
				wt.letGo()
				return true, fmt.Errorf("%w; nothing was taken, so the next wait takes these posts again", err)
			}

			wake, kept = nil, nil
		}

		spoolContext(wt.env, deliveryLines(wt.env, kept))
		if len(wake) > 0 {
			if wt.sid == mine && deliveringPath(wt.env) == "" {
				return claimThenPrint(wt, prev, self, record, w, wake)
			}

			if wt.sid == mine {
				// The cursors are about to move past these rows, so the
				// print is the only copy. Write it down first: a wait that
				// dies between here and the clear below leaves the posts
				// for the session's next turn (waitdeliver.go).
				holdDelivery(wt.env, deliveryLines(wt.env, wake))
				saveErr := commitWaiterCursors(wt)
				prev.Positions = positions(wt.env, wt.subs)
				_ = recordWaiter(wt.env, prev)
				*self = prev
				record()
				wt.letGo()
				if err := printScreened(wt.env, w, wake, wt.screenFlags(wake)); err == nil {
					clearDelivery(wt.env)
				}
				// The posts are printed either way; a position that did not
				// save ends the wait with why, not a quiet exit 0 that the
				// next wait would repeat.
				return true, saveErr
			}

			// Another seat's wait, served from here: its wake file is the
			// copy. One that could not be written moves no cursor, so the
			// rows come again (the claim stays, and only keeps the other
			// side off them).
			if err := handWake(wt, formatScreened(wt.env, wake, wt.flags)); err != nil {
				logLine(wt.env, "wake", err.Error())
				unclaimHandled(wt.env, wake)
				wt.heads = nil
			}
		}
	}

	saveErr := commitWaiterCursors(wt)
	prev.Positions = positions(wt.env, wt.subs)
	_ = writeWaiterState(wt.env, prev)
	if wt.sid == mine {
		*self = prev
		record()
		if saveErr != nil {
			return true, saveErr
		}
	}

	if report := toReport(wt.env, wt.fail, since, prev.Reported, now, allFailed && *failN >= WaitMaxFailures, retrying); len(report) > 0 {
		prev.Reported = append(prev.Reported, report...)
		sort.Strings(prev.Reported)
		_ = writeWaiterState(wt.env, prev)
		err := waitFailure(wt.env, wt.fail, report, allFailed, len(wt.slow))
		if wt.sid == mine {
			*self = prev
			record()
			return true, err
		}

		_ = os.WriteFile(failFile(wt.env), []byte(err.Error()), 0o600)
	}

	if wt.sid != mine {
		failuresBySession[wt.sid] = *failN
	}

	return false, nil
}

// servedWaiterGone says a waiter the round listed no longer waits: its
// wait lock is free, or its session ended after it started.
func servedWaiterGone(wt *waitSession) bool {
	return !waitHeld(waitDir(wt.env)) || sessionEndedSince(wt.env, time.UnixMilli(wt.state.StartedMs))
}

// Test seams, nil in use: roundPause runs before a served waiter's
// delivery lock is taken, with the rows the round read for it; rechecked
// runs once a served waiter with posts to take has passed finishWaiter's
// recheck.
var (
	roundPause func(sid string, rows int)
	rechecked  func(sid string)
	// recordPause runs between the read and the write of a waiter's record.
	recordPause func(session string)
)

// writeWaiterState records a round's outcome in a waiter's wait.json. The
// poller read that record at the start of the round; a waiter that took the
// session over since (a newer hook or wait, after the claim handover) has
// written its own, which keeps its pid, start, host, kind and identity, and
// gets only the round's outcome. The read and the write are under the
// record's lock, so a newer waiter cannot record itself between them. While
// another holds the lock the outcome is left out: the next round writes one.
// A lock that cannot be had at all (a file system with none) stops no write.
func writeWaiterState(env Env, round WaitState) error {
	release, err := lockWaitRecord(env)
	if errors.Is(err, errLocked) {
		return err
	}

	if err == nil {
		defer release()
	}

	cur, ok := readWaitState(waitFile(env))
	if ok && (cur.PID != round.PID || cur.StartedMs != round.StartedMs) {
		cur.LastOkMs, cur.LastError, cur.Positions = round.LastOkMs, round.LastError, round.Positions
		cur.Unreadable, cur.Reported, cur.UnreachableSinceMs = round.Unreadable, round.Reported, round.UnreachableSinceMs
		round = cur
	}

	if recordPause != nil {
		recordPause(env.Session)
	}

	return writeJSONFile(waitFile(env), round)
}

// recordWaiter writes the record of the wait that holds this session, which
// is this process. It is written also when the lock cannot be had: with no
// record of its own, the session reads as the wait before it.
func recordWaiter(env Env, state WaitState) error {
	if release, err := lockWaitRecord(env); err == nil {
		defer release()
	}

	return writeJSONFile(waitFile(env), state)
}

// waitRecordLockWait bounds the wait for a record's lock, which is held for
// one read and one write of a small file.
var waitRecordLockWait = 2 * time.Second

// lockWaitRecord takes the lock on a waiter's wait.json. It is not
// wait.lock, which the waiter holds for as long as it waits.
func lockWaitRecord(env Env) (release func(), err error) {
	if err := os.MkdirAll(waitDir(env), 0o700); err != nil {
		return nil, err
	}

	deadline := time.Now().Add(waitRecordLockWait)
	for {
		f, err := tryLock(filepath.Join(waitDir(env), "record.lock"))
		if err == nil {
			return func() { f.Close() }, nil
		}

		if !errors.Is(err, errLocked) || time.Now().After(deadline) {
			return nil, err
		}

		time.Sleep(2 * time.Millisecond)
	}
}

// claimThenPrint delivers a wait that has no session (a terminal) that is
// also the poller. finishWaiter has claimed the posts from the sessions
// here already (handled.go); under the handled lock this writes them to the
// terminal's own wake file and saves the cursors, then lets the lock go and
// prints from the wake file (takeDelivery), which removes it only once the
// write returned no error. So the guarantee is: no post is lost for this
// identity on this machine: it is either handled by a session here, or
// printed by the terminal at least once; a kill mid-print may repeat that
// post once, with the same id. A session's wait holds its copy in
// delivering.jsonl instead.
//
// One repeat is not mid-print: a kill after the wake file is written and
// before the cursors and left posts are (commitWaiterCursors) leaves both
// the wake file and the rows behind the cursor, so the next wait prints
// those posts twice, with the same ids.
func claimThenPrint(wt *waitSession, prev WaitState, self *WaitState, record func(), w io.Writer, wake []pendingPost) (bool, error) {
	if err := writeWake(wt.env, formatScreened(wt.env, wake, wt.flags)); err != nil {
		wt.letGo()
		return true, fmt.Errorf("the posts could not be held for printing (%v); the cursors did not move, so the next wait takes them again", err)
	}

	saveErr := commitWaiterCursors(wt)
	prev.Positions = positions(wt.env, wt.subs)
	_ = recordWaiter(wt.env, prev)
	*self = prev
	record()
	wt.letGo()
	if err := takeDelivery(wt.env, w); err != nil && !errors.Is(err, errWakePrinted) {
		return true, err
	}

	return true, saveErr
}

// ownCursor is where this seat has read name up to, read now: a session's
// own record, or for a terminal the machine record, which every session
// here also moves forward past what it has handled.
func ownCursor(env Env, name string) (int64, bool) {
	if env.Session == "" {
		m, ok := readMachine(env, name)
		return m.Cursor, ok
	}

	st, ok := readSession(env, name)
	if ok || !isViewer(env) {
		return st.Cursor, ok
	}

	// A viewer not seated on name yet starts at the backstop (viewer.go).
	m, ok := readMachine(env, name)
	if !ok {
		return 0, false
	}

	return viewerStart(env, m), true
}

// advanceMachine moves the terminal's cursor, the machine record, forward
// to head. It reads the record again rather than writing back a snapshot
// from the start of the round: a session may have moved it further
// meanwhile, and it is never moved back; a follow left while the round
// ran stays left.
func advanceMachine(env Env, name string, head int64) error {
	m, ok := readMachine(env, name)
	if !ok || head <= m.Cursor {
		return nil
	}

	m.Cursor = head
	return writeJSONFile(subFile(env, name), m)
}

// commitWaiterCursors saves each conversation's new position and answers
// the first that could not be saved.
func commitWaiterCursors(wt *waitSession) error {
	if wt.heads == nil {
		return nil
	}
	var first error
	for i := range wt.subs {
		s := &wt.subs[i]
		head, ok := wt.heads[s.Name]
		if !ok {
			continue
		}

		var err error
		switch {
		case wt.env.Session == "":
			// What the terminal left to sessions, and settled, is written
			// down before its cursor passes it (handled.go), whether or
			// not the cursor moves this round.
			err = recordLeft(wt.env, *s, wt.left[s.Name], wt.settled[s.Name])
			if err == nil && head != s.Cursor {
				err = advanceMachine(wt.env, s.Name, head)
			}
		case head != s.Cursor:
			moved := *s
			moved.Cursor = head
			err = saveHandled(wt.env, moved, wt.prev[s.Name], wt.drops[s.Name])
		}

		if err != nil {
			if first == nil {
				first = cursorSaveError(s.Name, err)
			}

			continue
		}

		s.Cursor = max(s.Cursor, head)
	}

	if first != nil {
		logLine(wt.env, "cursor", first.Error())
	}
	return first
}

// toReport answers the failing conversations the agent should now be told
// about and has not been: refused outright, failing for WaitNoSuccess, or
// all of them failing for WaitMaxFailures rounds. A conversation in retrying
// got a first 401 and is read again with a fresh credential before a refusal
// counts.
func toReport(env Env, failed map[string]error, since map[string]time.Time, reported []string, now time.Time, allDown bool, retrying map[string]bool) []string {
	var out []string
	for name, err := range failed {
		if hasName(reported, name) {
			continue
		}

		if retrying[name] {
			continue
		}
		if refusedForGood(env, err) {
			out = append(out, name)
			continue
		}
		if isTransientUnreachable(err) && !WaitExitOnUnreachable {
			continue
		}
		if allDown || now.Sub(since[name]) >= WaitNoSuccess {
			out = append(out, name)
		}
	}

	sort.Strings(out)
	return out
}

// waitFailure is the error a wait exits with. allFailed says that each
// conversation that answered this round failed; slow is how many did not
// answer yet.
func waitFailure(env Env, failed map[string]error, report []string, allFailed bool, slow int) error {
	// The directory refused this parley as too old: that is the one
	// thing to say, and main says it with how to update.
	for _, name := range report {
		if e, ok := clientver.AsTooOld(failed[name]); ok {
			return e
		}
	}

	detail := make([]string, 0, len(report))
	refused := true
	for _, name := range report {
		detail = append(detail, plainLine(fmt.Sprintf("%s: %v", name, failed[name])))
		refused = refused && refusedForGood(env, failed[name])
	}

	// A lost or changed sign-in (oidc.go) is one line, not an identity file.
	if err := signInFailure(env, failed, report); err != nil {
		return err
	}

	// Every one is refused only when each has answered, and with a refusal:
	// one that is slow, or fails for another reason, may still deliver.
	everyRefused := allFailed && slow == 0
	for _, err := range failed {
		everyRefused = everyRefused && refusedForGood(env, err)
	}

	switch {
	case everyRefused:
		tenant := env.Tenant
		if tenant == "" {
			tenant = "(the identity's default)"
		}

		return fmt.Errorf("wait: every followed conversation was refused, so nothing can be delivered (%s); identity file %s, tenant %s. Fix the identity or its access, then run `parley wait` again", strings.Join(detail, "; "), env.IdentityPath, tenant)
	case allFailed && !refused:
		return fmt.Errorf("wait: lost the directory, no conversation could be read (%s). Run `parley wait` again once it is reachable", strings.Join(detail, "; "))
	default:
		return fmt.Errorf("wait: cannot read %s. The other conversations are still followed; ask for access or `parley leave` it, then run `parley wait` again (it is not reported again while it stays unreadable)", strings.Join(detail, "; "))
	}
}

func anyUnauthenticated(failed map[string]error) bool {
	for _, err := range failed {
		if errors.Is(err, store.ErrUnauthenticated) {
			return true
		}
	}

	return false
}

func describeFailures(failed map[string]error) string {
	names := make([]string, 0, len(failed))
	for name := range failed {
		names = append(names, name)
	}

	sort.Strings(names)
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = plainLine(fmt.Sprintf("%s: %v", name, failed[name]))
	}

	return strings.Join(parts, "; ")
}

func describeEach(failed map[string]error) map[string]string {
	if len(failed) == 0 {
		return nil
	}

	out := make(map[string]string, len(failed))
	for name, err := range failed {
		out[name] = err.Error()
	}

	return out
}

// stillFailing drops from the reported conversations those this round read
// successfully: one that reads again may be reported again the next time it
// fails. Conversations this wait does not read keep their mark.
func stillFailing(reported []string, read []Subscription, failed map[string]error) []string {
	var out []string
	for _, name := range reported {
		_, failing := failed[name]
		waited := false
		for _, s := range read {
			waited = waited || s.Name == name
		}

		if failing || !waited {
			out = append(out, name)
		}
	}

	return out
}

// replacedOr is how a wait ends after yielding its lock: with the error that
// stopped it, or saying it was replaced.
//
// A rewake hook says nothing: its exit 0 wakes nobody, and the newer
// listener has the session. A wait replaced by the rewake hook says so, so
// the agent does not start another and take the session back.
func replacedOr(w io.Writer, claim string, mode waitMode, err error) (waitOutcome, error) {
	if err != nil {
		return waitEnded, err
	}

	switch {
	case mode.rewake:
	case strings.HasPrefix(claim, rewakeClaimPrefix):
		fmt.Fprintln(w, "replaced: parley's hook now listens for this session and wakes it when someone posts. Do not start `parley wait` again.")
	default:
		fmt.Fprintln(w, "replaced by a newer `parley wait` for this session; nothing to do.")
	}

	return waitReplaced, nil
}

func hasName(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}

	return false
}

// waitLock is a session's wait lock, held by the live wait.
type waitLock struct {
	path string
	f    *os.File
}

func (l *waitLock) release() {
	if l.f != nil {
		l.f.Close()
		l.f = nil
	}
}

// yield answers a newer wait's claim: it lets the lock go and reports
// replaced once some other wait really holds it. A claimer that does not
// take it within waitYield is gone (killed, or interrupted), so this wait
// takes the lock back, clears that claim and carries on. A lock that can
// neither be handed over nor taken back ends the wait with an error rather
// than letting it run unguarded.
func (l *waitLock) yield(ctx context.Context, env Env, claim string) (replaced bool, err error) {
	if l.f == nil {
		return true, nil // running without a lock: nothing to hand over
	}

	l.release()
	until := time.Now().Add(waitYield)
	for time.Now().Before(until) && readClaim(env) == claim {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}

	// Confirm the handover: another wait holds the lock on every try. A
	// single miss can be `parley status` or the Stop hook probing it.
	for try := 0; try < 3; try++ {
		f, err := tryLock(l.path)
		switch {
		case err == nil:
			l.f = f
			clearClaim(env, claim)
			return false, nil
		case !errors.Is(err, errLocked):
			return false, fmt.Errorf("wait: could not take the session's wait lock back: %w", err)
		}

		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(70 * time.Millisecond):
		}
	}

	return true, nil
}

// claimWait makes this the session's only wait. A wait already running is
// asked to hand over through wait.claim and lets the lock go at its next
// check; this one takes it. A claim is cleared only by the wait that wrote
// it, or by the wait that decided its writer is gone.
func claimWait(ctx context.Context, env Env, token string) (*waitLock, error) {
	if err := os.MkdirAll(waitDir(env), 0o700); err != nil {
		return nil, err
	}

	lock := &waitLock{path: filepath.Join(waitDir(env), "wait.lock")}
	f, err := tryLock(lock.path)
	claimed, superseded := false, false
	if errors.Is(err, errLocked) {
		claimed = os.WriteFile(claimFile(env), []byte(token), 0o600) == nil
		until := time.Now().Add(waitClaimTimeout)
		for errors.Is(err, errLocked) && time.Now().Before(until) {
			select {
			case <-ctx.Done():
				if claimed {
					clearClaim(env, token)
				}

				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}

			// The wait that saw this claim gave the lock up for waitYield. When
			// this one was slower than that, it took the lock back and cleared
			// the claim: claim again. Not when a newer wait has claimed, or has
			// the session: this one may have been stopped while it did.
			switch cur := readClaim(env); {
			case cur != "" && cur != token, heldByNewer(env, token):
				superseded = true
			case cur == "" && claimed && !superseded:
				claimAgain(env, token)
			}

			f, err = tryLock(lock.path)
		}
	}

	if claimed {
		clearClaim(env, token)
	}

	if errors.Is(err, errLocked) {
		return nil, errors.New("wait: another `parley wait` for this session did not hand over; stop it and run again")
	}

	if err != nil {
		return lock, nil // no locking on this filesystem: run unguarded
	}

	lock.f = f
	return lock, nil
}

func claimFile(env Env) string { return filepath.Join(waitDir(env), "wait.claim") }

func readClaim(env Env) string {
	b, err := os.ReadFile(claimFile(env))
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(b))
}

// claimToAnswer is the claim of a wait that is to have the session of the one
// that holds token, or "". A wait gives way to a newer one only. An older
// one's claim can come late, from a process that was stopped: it is cleared,
// and that one ends at its limit. A token that does not say when it began is
// answered.
//
// Known limit: the time is the machine's clock. When that goes back, a new
// wait looks older than the holder until the clock passes the holder's start:
// it ends at its limit and says so. To stop the holder is the way out.
func claimToAnswer(env Env, token string) string {
	claim := readClaim(env)
	if claim == "" || claim == token {
		return ""
	}

	theirs, ok := claimSince(claim)
	if ours, mine := claimSince(token); ok && mine && theirs < ours {
		clearClaim(env, claim)
		return ""
	}

	return claim
}

// claimSince is when the wait that wrote a claim began (runWait's token:
// pid-nanoseconds, with rewakeClaimPrefix in front for a hook).
func claimSince(token string) (int64, bool) {
	_, since, ok := strings.Cut(strings.TrimPrefix(token, rewakeClaimPrefix), "-")
	if !ok {
		return 0, false
	}

	ns, err := strconv.ParseInt(since, 10, 64)
	return ns, err == nil && ns > 0
}

// heldByNewer says that the session's record is of a wait that began after
// the one of token. A holder of an older parley answers every claim
// (claimToAnswer), so the older wait must not make one. That holder records
// no SinceNs: its StartedMs can only be too late, and then this wait does not
// claim again, as in that parley.
func heldByNewer(env Env, token string) bool {
	since, ok := claimSince(token)
	w, recorded := readWaitState(waitFile(env))
	if !ok || !recorded {
		return false
	}

	if w.SinceNs != 0 {
		return w.SinceNs > since
	}

	return w.StartedMs > since/int64(time.Millisecond)
}

// claimAgain writes a claim only where there is none: a newer wait may have
// claimed since the last look.
func claimAgain(env Env, token string) {
	f, err := os.OpenFile(claimFile(env), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}

	_, _ = f.WriteString(token)
	_ = f.Close()
}

// clearClaim removes wait.claim if it still holds token.
func clearClaim(env Env, token string) {
	if readClaim(env) == token {
		_ = os.Remove(claimFile(env))
	}
}

// positions is each waited conversation's cursor after the round, read back
// from what the round saved.
func positions(env Env, waited []Subscription) map[string]int64 {
	out := make(map[string]int64, len(waited))
	for _, s := range Subscriptions(env) {
		for _, w := range waited {
			if w.Name == s.Name {
				out[s.Name] = s.Cursor
			}
		}
	}

	return out
}

// waitSet is the subscriptions to wait on.
func waitSet(ctx context.Context, env Env, names []string) ([]Subscription, error) {
	subs := Subscriptions(env)
	if len(subs) == 0 {
		return nil, errors.New("wait: not following any conversation; join one first")
	}

	if len(names) == 0 {
		return subs, nil
	}

	var out []Subscription
	for _, name := range names {
		found := false
		for _, s := range subs {
			if s.Name == name || s.ID == name || (s.Label != "" && strings.EqualFold(s.Label, name)) {
				out = append(out, s)
				found = true
			}
		}

		if !found {
			return nil, fmt.Errorf("wait: not following %q; join it first", name)
		}
	}

	return out, nil
}
