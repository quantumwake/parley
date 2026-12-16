package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/quantumwake/parley/pkg/procsession"
)

// A wait consumes what it delivers: it prints the new posts and moves this
// session's cursors past them, so the same rows are never shown twice. That
// is only safe while the printing reaches an agent.
//
// It stops reaching one in two ways, and both have happened:
//
//   - `parley wait > /dev/null 2>&1 &` — the posts are read off the
//     conversation and written to a sink. The cursor moves; nobody ever
//     sees them.
//   - `parley wait &` inside a tool call — the shell exits when the call
//     returns and the wait is reparented to init. Whatever it writes from
//     then on goes nowhere: under Claude Code a tool call's stdout is a
//     regular FILE the harness reads only while the call is open, so the
//     writing keeps succeeding and the posts are still lost. It goes on
//     polling, pinging presence as "listening", and holding the identity
//     poller lock, for a session that has gone deaf.
//
// Telling agents to remember not to do this is not a fix. The rule belongs
// here: a wait that cannot be heard must not consume. So it
//
//  1. refuses to start when its output is a sink,
//  2. retires as soon as its shell is gone and its pipe has no reader,
//  3. and, on the path where it can be heard, writes the delivery down
//     before printing it and clears it only afterwards — so a wait killed
//     mid-delivery leaves the posts for the session's next turn instead of
//     taking them with it.

// ErrWaitDiscarded: the wait was pointed at /dev/null.
var ErrWaitDiscarded = errors.New("`parley wait` prints the posts it takes off the conversation, and this one's output goes to /dev/null: the posts would be marked read and shown to nobody. Run it as a background shell task (Bash run_in_background) with its output left alone")

// ErrWaitOrphaned: the shell that started the wait is gone.
var ErrWaitOrphaned = errors.New("the shell that started this wait has exited, so nothing is reading its output; stopping now leaves the posts unread instead of consuming them. Run `parley wait` as a background shell task (Bash run_in_background), not with `&`")

// waitCanDeliver answers whether this process can still hand posts to an
// agent. Tests replace it; Wait asks before it starts and on every round,
// because a wait is orphaned after the fact, not at birth.
var waitCanDeliver = func(env Env) error { return canDeliverTo(os.Stdout, os.Getppid(), agentSession(env)) }

// canDeliverTo judges one wait's ability to be heard. session is the agent
// session this wait exists to wake; empty means a person at a terminal or
// a script (a viewer, viewer.go), who is the reader themselves.
func canDeliverTo(out *os.File, ppid int, session string) error {
	if out == nil {
		return ErrWaitDiscarded
	}

	fi, err := out.Stat()
	if err != nil {
		return nil // unknowable: leave the wait alone rather than guess
	}

	if isNull(fi) {
		return ErrWaitDiscarded
	}

	// An orphan is one whose shell has exited (reparented to init). What it
	// writes then depends on who was meant to read it:
	//
	//   - a terminal: a person is watching the screen. Leave it alone.
	//   - a person's own redirect with no session (`nohup parley wait > log
	//     &`): they can read the log afterwards. Leave it alone.
	//   - an agent session's output, pipe or file: the only reader was the
	//     tool call that has now returned, so nothing will ever read it.
	//     File or pipe makes no difference — under Claude Code it is a file,
	//     and writing to it still succeeds. Retire.
	//
	// The session is what makes this safe, and it is nearly always there:
	// SessionFromEnv reads PARLEY_SESSION, CLAUDE_CODE_SESSION_ID,
	// GROK_SESSION_ID, and the Codex ids, and Claude Code exports the second into every tool
	// call, so an agent's wait under Claude Code or Grok always has one. A
	// host that exports none of the three leaves its waits session-less, so
	// they are spared here like a person's and go on consuming the
	// _terminal cursor — no worse than before this rule existed, but such a
	// host should export PARLEY_SESSION to be covered by it.
	//
	// Known limit: this reads orphanhood as "reparented to pid 1". Where a
	// subreaper is in the way (a Linux systemd user session,
	// PR_SET_CHILD_SUBREAPER) an orphan is reparented to the subreaper
	// instead, so it is not detected and the wait stays up. That is the
	// conservative direction — a wait that should retire keeps running,
	// rather than a working one being retired — and the hold-before-print
	// copy still covers the delivery it was in the middle of.
	if ppid == 1 && session != "" && fi.Mode()&os.ModeCharDevice == 0 {
		return ErrWaitOrphaned
	}

	return nil
}

// isNull reports whether this is /dev/null. Both a terminal and /dev/null
// are character devices, so the mode bits cannot tell them apart; the
// device and inode can.
func isNull(fi os.FileInfo) bool {
	if fi.Mode()&os.ModeDevice == 0 {
		return false
	}

	null, err := os.Stat(os.DevNull)
	if err != nil {
		return false
	}

	return os.SameFile(fi, null)
}

// deliveringPath holds the posts a wait is in the middle of printing. It
// exists only between the write and the print, which is the window where a
// death would otherwise lose them: the cursors move in that window, so the
// rows will not be offered again.
func deliveringPath(env Env) string {
	if printsLikeTerminal(env) {
		return "" // its copy is a wake file its next wait prints
	}

	return filepath.Join(sessionsDir(env), env.Session, "delivering.jsonl")
}

// holdDelivery writes the lines down before they are printed.
func holdDelivery(env Env, lines []string) {
	path := deliveringPath(env)
	if path == "" || len(lines) == 0 {
		return
	}

	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}

	var b []byte
	for _, l := range lines {
		j, err := json.Marshal(l)
		if err != nil {
			continue
		}

		b = append(b, append(j, '\n')...)
	}

	_ = os.WriteFile(path, b, 0o600)
}

// clearDelivery forgets them, once the print has returned.
func clearDelivery(env Env) {
	if path := deliveringPath(env); path != "" {
		_ = os.Remove(path)
	}
}

// drainDelivery answers posts a wait printed but may not have been heard
// saying, and forgets them. The session's next turn shows them. A wait that
// died between the print and the clear makes this a duplicate; a wait that
// died before the print makes it the only copy. Duplicated beats lost.
func drainDelivery(env Env) []string {
	path := deliveringPath(env)
	if path == "" {
		return nil
	}

	// Taken by rename, to a name of this take's own (takeFile), like the
	// context spool: two drains at once cannot make these lines vanish
	// unread.
	var out []string
	if taken, ok := takeFile(path); ok {
		out = readTaken(taken)
	}

	for _, taken := range strandedTakes(path) {
		out = append(out, readTaken(taken)...)
	}

	return out
}

// strandedTakes takes over what a take of path left when it died before it
// was done (takeFile's <path>.taken.<pid>.<n>, its process gone or the
// file old), renaming each to a take of this process's own, and answers
// those names.
func strandedTakes(path string) []string {
	if path == "" {
		return nil
	}

	dir, base := filepath.Split(path)
	prefix := base + ".taken."
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}

		fi, err := e.Info()
		if err != nil || (!heldAdoptable(strings.TrimPrefix(name, prefix)) && time.Since(fi.ModTime()) < heldStale) {
			continue
		}

		mine := filepath.Join(dir, fmt.Sprintf("%s%d.%d", prefix, os.Getpid(), takeSeq.Add(1)))
		if os.Rename(filepath.Join(dir, name), mine) == nil {
			out = append(out, mine)
		}
	}

	return out
}

// sweepEvery is how often a poller tidies the seats' directories.
const sweepEvery = time.Hour

// seatGone is how long the files of a session that is no longer live are
// kept: its wakes and held reads are its own, and nobody else prints them.
const seatGone = 7 * 24 * time.Hour

var lastSweep atomic.Int64

// sweepSeats tidies what crashes leave in the seats' directories, at most
// once per sweepEvery: temporary files older than an hour in any seat, and
// in a session that has not been live for seatGone its wakes and held
// reads. The terminal's wakes are never swept: they are the terminal's
// only copy. A dead viewer's seat is removed whole once nothing in it
// waits to be printed (sweepViewer). Other directories are left; a gone
// session is ignored where it matters (seatLive).
func sweepSeats(env Env) {
	now := time.Now()
	if last := lastSweep.Load(); last != 0 && now.Sub(time.Unix(0, last)) < sweepEvery {
		return
	}

	lastSweep.Store(now.UnixNano())
	sweepSeatsNow(env, now)
}

// sweptStamp marks when a seat sweep last ran on this machine, for the
// short-lived processes that sweep too (sweepFromViewer).
func sweptStamp(env Env) string { return filepath.Join(sessionsDir(env), ".swept") }

// sweepFromViewer sweeps from a viewer's read or wait, at most once per
// sweepEvery across every process here: a machine with no poller (a cron
// job's runs, each its own seat) must not grow a seat per run forever.
func sweepFromViewer(env Env) {
	now := time.Now()
	if fi, err := os.Stat(sweptStamp(env)); err == nil && now.Sub(fi.ModTime()) < sweepEvery {
		return
	}

	if err := os.MkdirAll(sessionsDir(env), 0o700); err != nil {
		return
	}

	if err := os.WriteFile(sweptStamp(env), nil, 0o600); err != nil {
		return
	}

	sweepSeatsNow(env, now)
}

// sweepSeatsNow is one sweep (sweepSeats).
func sweepSeatsNow(env Env, now time.Time) {
	dirs, _ := os.ReadDir(sessionsDir(env))
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}

		sweepViewer(env, d.Name())
		// A viewer's copies are the backstop's, like the terminal's: the
		// next viewer's wait prints them (orphanSeats), so they are kept.
		gone := d.Name() != terminalSeat && !procsession.IsDerived(d.Name()) && !seatLive(env, d.Name())
		dir := filepath.Join(sessionsDir(env), d.Name())
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			fi, err := e.Info()
			if err != nil || fi.IsDir() {
				continue
			}

			age := now.Sub(fi.ModTime())
			name := e.Name()
			tmp := strings.HasPrefix(name, ".wake.tmp") || strings.HasPrefix(name, ".held.tmp")
			seatFile := strings.HasPrefix(name, "wake.") || strings.HasPrefix(name, heldReadPrefix)
			if (tmp && age > time.Hour) || (gone && seatFile && age > seatGone) {
				_ = os.Remove(filepath.Join(dir, name))
			}
		}
	}
}

// keepUnshown keeps lines a turn did not show for the next prompt: kept
// posts in the context spool, a cut-off read's lines in a held file again.
func keepUnshown(env Env, lines []string, fromRead map[string]bool) {
	var spool, again []string
	for _, l := range lines {
		if fromRead[l] {
			again = append(again, l)
			continue
		}

		spool = append(spool, l)
	}

	spoolContext(env, spool)
	rehold(env, again)
}

// rehold puts held read lines a turn had no room for back in a held file
// of their own, let go (pid 0), for the next turn.
func rehold(env Env, lines []string) {
	if len(lines) == 0 {
		return
	}

	var b []byte
	for _, l := range lines {
		j, _ := json.Marshal(l)
		b = append(append(b, j...), '\n')
	}

	path, err := writeHeld(filepath.Join(sessionsDir(env), env.Session), heldReadPrefix, ".jsonl", b)
	if err != nil {
		spoolContext(env, lines) // better kept, capped, than dropped
		return
	}

	letHeldGo(path, heldReadPrefix)
}

// drainHeldReads answers the copies `parley read` held for this session
// and did not get to forget: its print failed (it let them go) or it died
// mid-print (handled.go). A copy whose reader is still printing is left.
//
// It also answers what an earlier turn's hook took and did not get to write
// out (heldTurnPrefix): killed by its host, or its output discarded. A hook
// is one turn, so a turn's copy left by this process is an earlier turn's
// (not mine, this turn's own); another process's is adopted once that
// process is gone or turnStale has passed.
func drainHeldReads(env Env, mine string) []string {
	dir := filepath.Join(sessionsDir(env), env.Session)
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, name)
		if !strings.HasSuffix(name, ".jsonl") || path == mine {
			continue
		}

		fi, err := e.Info()
		if err != nil {
			continue
		}

		age := time.Since(fi.ModTime())
		switch {
		case strings.HasPrefix(name, heldReadPrefix):
			if !heldAdoptable(strings.TrimPrefix(name, heldReadPrefix)) && age < heldStale {
				continue
			}
		case strings.HasPrefix(name, heldTurnPrefix):
			rest := strings.TrimPrefix(name, heldTurnPrefix)
			if !heldAdoptable(rest) && !heldByMe(rest) && age < turnStale {
				continue
			}
		default:
			continue
		}

		if taken, ok := takeFile(path); ok {
			out = append(out, readTaken(taken)...)
		}
	}

	return out
}

// forgetHeld removes a turn's held copy once its posts are written out.
func forgetHeld(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}

// deliveryLines renders posts the way an injected turn shows them, so a
// delivery recovered at the next turn reads like the rest of that turn.
func deliveryLines(env Env, wake []pendingPost) []string {
	out := make([]string, 0, len(wake))
	judge := newPostJudge(env)
	for _, it := range wake {
		out = append(out, renderPostLine(postLine{Form: formList, Channel: it.sub.Shown(), Work: it.work, Judge: judge, Event: it.e, Pos: it.pos, Limit: InjectMaxPostBytes}))
	}

	return out
}
