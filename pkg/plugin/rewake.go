package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/capture"
)

// Waking an idle Claude Code session without a `parley wait` the agent has
// to start and re-start itself.
//
// In plain words: Claude Code runs a hook marked asyncRewake in the
// background, and when that hook exits with code 2 it wakes the session,
// idle or not, and shows the hook's stderr to the model. parley installs one
// on Stop and on SessionStart: `parley hook rewake`. It blocks until a post
// for this session is handed to it, writes the posts to stderr, and exits 2.
// The next Stop starts the next one. Nothing in the agent has to remember to
// listen.
//
// The hook is only a waiter. Reading the conversations is done by one
// long-lived listener per data directory, `parley listen`, which the hook
// starts when none is running. It holds the identity poller lock, keeps the
// doorbell's tails, and serves every session that has a waiter, exactly as
// a session's `parley wait` does when it holds that lock: it moves the
// session's cursors past the posts only after writing them to that
// session's wake file (wait.go finishWaiter). The hook takes the wake file
// by rename, writes it, and removes the taken copy only after the write
// returned (takeHeld). So:
//
//   - one listener per session: the hook claims the session's wait lock like
//     any wait, and a newer hook, or a `parley wait`, replaces it through
//     the same claim; the replaced one exits 0 and delivers nothing.
//   - one delivery per post per session: the cursor moves once, under the
//     session's delivery lock, and the wake file is taken by one rename.
//     A hook stopped before its write landed leaves the taken copy, which
//     the next hook delivers: a repeat, never a loss.
//
// The hook's lifetime is Claude Code's to end. It enforces the hook's
// timeout (SIGTERM), so the hook ends itself rewakeMargin before it, with
// exit 0 and nothing taken. From then until the session's next turn nothing
// wakes it; the posts wait behind its cursor and arrive at the next prompt
// (UserPromptSubmit) or the next hook. RewakeTimeout is the largest timeout
// a Claude Code timer holds, about 24.8 days, so that gap only opens for a
// session idle longer than that.
//
// Under `claude -p` and the SDK an asyncRewake hook runs in the foreground
// and its exit 2 blocks the stop (measured on 2.1.332: it re-ran the hook
// nine times before giving up), so there the hook exits 0 at once, and the
// session is told to use `parley wait` as before.

// RewakeTimeout is the hook timeout, in seconds, hooks/hooks.json gives
// `parley hook rewake`: 2^31-1 ms, the most a Claude Code (Bun) timer holds.
// A larger value is clamped to it with a warning.
const RewakeTimeout = 2147483

// rewakeMargin is how long before RewakeTimeout the hook ends itself, so
// Claude Code never stops it in the middle of a delivery.
const rewakeMargin = 2 * time.Minute

// rewakeLifetime is how long one rewake hook listens. Tests shorten it.
var rewakeLifetime = time.Duration(RewakeTimeout)*time.Second - rewakeMargin

// rewakeClaimPrefix marks a session claim written by a rewake hook, so the
// `parley wait` it replaces can say who took over.
const rewakeClaimPrefix = "rewake-"

// RewakeAdvice is how a Claude Code session with the rewake hook is told to
// be woken: arm once, and the hook does the rest.
const RewakeAdvice = "to be woken when someone posts, run `parley arm` once: parley's hook then listens for this session while you are idle, and a post wakes you. Do not run `parley wait`"

// RewakeMinClaude is the oldest Claude Code the hook listens under: the
// first release whose changelog names asyncRewake. The field may be older,
// but a Claude Code without it runs the hook in the foreground, where a
// listening hook would hold the Stop for up to RewakeTimeout. So an older
// one gets `parley wait`, as before.
const RewakeMinClaude = "2.1.287"

// rewakeInteractive says this Claude Code runs the asyncRewake hook in the
// background: the interactive terminal CLI (CLAUDE_CODE_ENTRYPOINT=cli)
// and no older than RewakeMinClaude where the version is known.
//
// It is an allowlist. Under -p and the SDK (sdk-cli, sdk-ts, sdk-py) an
// asyncRewake hook runs in the foreground and blocks the stop (measured).
// Claude Desktop, the IDE extensions, an unset entrypoint and builds
// older than the variable are untested, and a listening hook run in the
// foreground there would hold the Stop for up to RewakeTimeout. They all
// get `parley wait`.
func rewakeInteractive() bool {
	if os.Getenv("CLAUDE_CODE_ENTRYPOINT") != "cli" {
		return false
	}

	v := claudeVersion()
	return v == "" || !NewerVersion(v, RewakeMinClaude)
}

// claudeVersion is the running Claude Code's version, or "" when it is not
// known. A native install exports CLAUDE_CODE_EXECPATH as
// .../claude/versions/<version>; other installs (npm) name no version.
func claudeVersion() string {
	v := filepath.Base(os.Getenv("CLAUDE_CODE_EXECPATH"))
	if parseVersion(v) == nil {
		return ""
	}

	return v
}

// rewakeFor says a hook in this process speaks for a Claude Code session
// whose listener is the rewake hook: the hook is installed beside it
// (--rewake) and the session is interactive.
func rewakeFor(env Env, claude bool) bool {
	return env.Rewake && claude && OnClaude() && rewakeInteractive()
}

// listenAdvice is the advice a session gets on how to be woken.
func listenAdvice(env Env, claude bool) string {
	if rewakeFor(env, claude) {
		return RewakeAdvice
	}

	return WaitAdviceFor(claude)
}

// rewakeShell says a command run from a Claude Code session's shell (Bash
// tool) belongs to a session whose host runs the rewake hook.
func rewakeShell(env Env) bool {
	return OnClaude() && rewakeInteractive() && RewakeHost(env)
}

// RewakeShell is rewakeShell for `parley arm`: the session's host runs the
// rewake hook and this command runs in its interactive Claude Code.
func RewakeShell(env Env) bool { return rewakeShell(env) }

// shellAdvice is listenAdvice for a command the agent ran itself (join,
// create): it cannot see the hook's flag, only the session's marker.
func shellAdvice(env Env) string {
	if rewakeShell(env) {
		return RewakeAdvice
	}

	return WaitAdviceFor(OnClaude())
}

// rewakeHostPath marks a session whose host runs the rewake hook. The hook
// writes it on every start, armed or not, so `parley arm`, run from the
// agent's shell, knows the hook will listen.
func rewakeHostPath(env Env) string {
	return filepath.Join(sessionsDir(env), env.Session, "rewake")
}

// forgetRewakeHost removes the marker for session, in the data directory
// env resolves to.
func forgetRewakeHost(env Env, session string) {
	env.Session = session
	_ = removeMarker(rewakeHostPath(env))
}

// RewakeHost says this session's host has run parley's rewake hook.
func RewakeHost(env Env) bool {
	return env.Session != "" && markerSet(rewakeHostPath(env))
}

// rewakeArmed is a session whose rewake hook will listen: armed, not
// disarmed.
func rewakeArmed(env Env) bool {
	return env.Session != "" && markerSet(armedPath(env)) && !markerSet(disarmedPath(env))
}

// hookListens says an armed session's host runs the rewake hook, so a
// `parley wait` started in it anyway hands back to the hook when it ends,
// and must not ask to be started again.
func hookListens(env Env) bool {
	return rewakeShell(env) && rewakeArmed(env)
}

// rewakeCanDeliver judges a rewake hook's stderr, which is what Claude Code
// reads, the way waitCanDeliver judges a wait's stdout. Tests replace it.
var rewakeCanDeliver = func(env Env) error { return canDeliverTo(os.Stderr, os.Getppid(), env.Session) }

// RewakeHook is `parley hook rewake`, Claude Code's asyncRewake hook. It
// answers the exit code: 2 when it wrote posts, or why it stopped
// listening, to stderr (the wake); 0 when it ends with nothing for the
// agent, including when it was told to stop (SIGTERM: Claude Code's
// timeout or exit, the session ending, `parley disarm`); 1 on an error
// already reported for this session (rewakeFailed). stdin is the hook
// input; session_id names the session.
func RewakeHook(ctx context.Context, env Env, stdin io.Reader, stderr io.Writer) int {
	started := time.Now()
	raw, err := io.ReadAll(stdin)
	if err != nil {
		return 0
	}

	// The payload must be Claude Code's, as the Stop hook requires before
	// it defers to this one (rewakeFor), and so must the process's
	// environment: OnClaude rules out Grok and Cursor running Claude's
	// hooks.
	in, host, err := capture.DecodeHook(raw, env.HookEvent)
	if err != nil || host != capture.HostClaude || !OnClaude() || in.SessionID == "" {
		return 0
	}

	// Parley is off for this session or directory (pkg/scope): no listener.
	if !ScopeAt(in.SessionID, in.CWD).On {
		return 0
	}

	// Under -p or the SDK the hook cannot listen: this session's marker,
	// left by an earlier interactive run, must not say it does.
	if !rewakeInteractive() {
		forgetRewakeHost(env, in.SessionID)
		return 0
	}

	// The same profile and identity the session's other hooks resolve.
	setProfileHints(in.SessionID, in.CWD)
	defer setProfileHints("", "")
	if p := CurrentProfile(); !sameProfile(p, env.Profile) {
		env = EnvFromProcess()
	}

	// Too old for the directory: nothing to listen with. The prompt hook
	// tells the agent why (floor.go); waking the session here for it would
	// wake it again at every idle.
	if env.Refused != nil || FloorStop(env) != nil {
		return 0
	}

	env.Session = in.SessionID
	machine := env // the profile's own identity: the terminal's
	env = env.ResolveActing(in.SessionID, in.CWD)
	_ = writeMarker(rewakeHostPath(env))
	// The session start carries state from another profile (carry.go); this
	// hook starts beside it and must see the armed marker it writes.
	carryProfileState(ctx, env)
	if !rewakeArmed(env) {
		return 0
	}

	if IdentityFits(env) != nil || (authorOf(env) == "" && fileStore(env) == "") || len(Subscriptions(env)) == 0 {
		return 0
	}

	mode := waitMode{rewake: true, since: started, ended: func(releaseWait func()) { handOverEnded(env, machine, releaseWait) }}
	out, err := runWait(ctx, env, nil, rewakeLifetime, stderr, mode)
	switch {
	case err == nil && out == waitDelivered:
		return 2
	case ctx.Err() != nil, errors.Is(err, errSessionEnded):
		// Told to stop, or its session ended: what it had taken was let go
		// (takeHeld), and nobody reads this hook's output.
		return 0
	case err != nil:
		return rewakeFailed(env, err, stderr)
	}

	return 0
}

// endRewakeWaiter stops this session's rewake hook when the session ends
// (SessionEnd). After /clear or /resume to another conversation, Claude
// Code discards what a running background hook returns, but does not stop
// the hook. Left running, it would keep the session's wait lock, so the
// listener would go on claiming posts for the session and moving its
// cursor, and the hook's wake would be thrown away: a lost post. Stopped,
// a waiting hook takes nothing, and one in its take lets it go (takeHeld);
// the session has no waiter, so the listener hands it no more posts. They
// stay behind its cursor, and a hook in the same session (a resume)
// delivers them.
//
// Two ways, so the stop holds on every platform:
//
//   - the ended marker (markSessionEnded), which the hook reads every
//     500 ms and just before each take, and on which it exits 0 without
//     taking. This needs nothing but the file system;
//   - SIGTERM, the fast path, where the pid can be proved to be parley's
//     hook (arm_unix.go; `ps` cannot run under a macOS seatbelt or without
//     procps, and Windows has no stop). Its failure is logged.
//
// Every reason is handled alike (clear, resume, logout, prompt_input_exit,
// other): on exit Claude Code stops the hook itself as well. Only a hook
// started before this SessionEnd is stopped, so a hook a SessionStart
// starts for the same session afterwards is left alone.
func endRewakeWaiter(env Env, endedAt time.Time) {
	if env.Session == "" {
		return
	}

	if err := markSessionEnded(env, endedAt); err != nil {
		logLine(env, "rewake", "session end marker: "+err.Error())
	}

	err := stopWaiterIf(env, func(w WaitState) bool { return w.Rewake && w.StartedMs < endedAt.UnixMilli() })
	if err != nil {
		logLine(env, "rewake", "session end: "+err.Error())
	}
}

// handOverEnded is the last thing a rewake hook whose session ended does.
//
// In plain words: a post the listener handed this session in the moment
// before the hook saw the end (its claim was made, its cursor moved, its
// copy written to the session's wake files) would otherwise wait there for
// a resume that may never come. So the hook gives those copies to this
// machine's terminal seat, whose next `parley wait` prints them once.
//
// Order matters, and it is what makes this exact:
//
//  1. take the session's delivery lock: a listener round already handing
//     this session a post finishes first;
//  2. let the session's wait lock go: every later round finds the waiter
//     gone (finishWaiter's recheck) and hands it nothing;
//  3. under the delivery lock, move every wake file that is ready to take
//     (a take of this hook's own, then a whole new wake.q.* in the
//     terminal's directory, then the take removed).
//
// The session's claim and cursors stay as they are. The claim is firm (the
// session's cursor passed the post), so the terminal never reads the post
// itself: the moved copy is its only one. A resume of the session finds
// the files gone, and a terminal wait takes each one by one rename. A kill
// between the terminal copy and the removal leaves both, which repeats
// that post once, with the same id.
//
// Only when the session acts as the identity the terminal does, the
// profile's own. One pinned to another identity keeps its files for a
// resume (logged): one identity's posts never go to another's terminal.
func handOverEnded(session, machine Env, releaseWait func()) {
	// lockDelivery waits up to 5 s; a round whose gates run long holds it
	// longer, and this hook has nothing else to do.
	unlock, ok := lockDelivery(session)
	for try := 0; !ok && try < 12; try++ {
		unlock, ok = lockDelivery(session)
	}

	releaseWait()
	if !ok {
		logLine(session, "rewake", "session ended: its delivery lock stayed busy; its wake files are left for a resume")
		return
	}
	defer unlock()

	terminal := envForSession(machine, "_terminal")
	if identityKey(session) != identityKey(machine) || !terminalActsAs(terminal, machine) {
		if n := readyWakes(session); n > 0 {
			logLine(session, "rewake", fmt.Sprintf("session ended: %d wake file(s) left in %s for a resume: the session acts as another identity than this machine's terminal", n, waitDir(session)))
		}

		return
	}

	taken, _ := takeWake(session)
	moved := 0
	for _, p := range taken {
		b, err := os.ReadFile(p)
		if err == nil {
			err = handTerminal(terminal, handedOverBody(terminal, session.Session, string(b)))
		}

		if err != nil {
			logLine(session, "rewake", "session ended: a wake file stays for a resume: "+err.Error())
			letHeldGo(p, wakeTakenPrefix)
			continue
		}

		_ = os.Remove(p)
		moved++
	}

	if moved > 0 {
		logLine(session, "rewake", fmt.Sprintf("session ended: %d wake file(s) handed to the terminal", moved))
	}
}

// terminalActsAs says the terminal seat reads as machine's identity: it
// recorded none (it reads as the profile's own) or that one.
func terminalActsAs(terminal, machine Env) bool {
	w, ok := readWaitState(waitFile(terminal))
	return !ok || w.Identity == nil || identityKey(w.Identity.apply(machine)) == identityKey(machine)
}

// handTerminal gives the terminal one delivery the way a poller would
// (handWake): a file of its own, or appended to `wake` for a terminal wait
// of an older parley that reads nothing else.
func handTerminal(terminal Env, body string) error {
	if w, ok := readWaitState(waitFile(terminal)); ok && !w.WakeFiles && processAlive(w.PID) {
		return appendLegacyWake(terminal, body)
	}

	return writeWake(terminal, body)
}

// readyWakes counts a seat's wake files that are ready to take.
func readyWakes(env Env) int {
	entries, _ := os.ReadDir(waitDir(env))
	n := 0
	for _, e := range entries {
		if wakeReady(e) {
			n++
		}
	}

	return n
}

// wakeTrailerRe is the line a delivery ends with (wakeTrailer).
var wakeTrailerRe = regexp.MustCompile(`(?m)^(\d+) new posts\. Handle them[^\n]*\n?\z`)

// handedOverBody is a session's delivery as the terminal prints it: said
// where it came from, and ending with the terminal's own line rather than
// the session's ("parley's hook keeps listening for this session").
func handedOverBody(terminal Env, sid, body string) string {
	if m := wakeTrailerRe.FindStringSubmatchIndex(body); m != nil {
		n, _ := strconv.Atoi(body[m[2]:m[3]])
		body = body[:m[0]] + wakeTrailer(terminal, n)
	}

	return fmt.Sprintf("parley: handed over from session %s, which ended before it read these:\n", sid) + body
}

// errSessionEnded ends a rewake hook whose session ended after it started.
var errSessionEnded = errors.New("rewake: the session ended")

func sessionEndedPath(env Env) string { return filepath.Join(waitDir(env), "ended") }

// markSessionEnded records, atomically, that the session ended at at
// (unix ms). A session with no state directory has no hook to stop.
func markSessionEnded(env Env, at time.Time) error {
	if _, err := os.Stat(waitDir(env)); err != nil {
		return nil
	}

	return writeFileAtomic(sessionEndedPath(env), []byte(strconv.FormatInt(at.UnixMilli(), 10)))
}

// sessionEndedSince says this session ended after since: a SessionEnd
// started later than the hook did. A hook a SessionStart started after the
// SessionEnd is newer than the marker and goes on. A marker dated more
// than a minute ahead of now is a clock that went back, and is ignored
// rather than silencing every new hook.
func sessionEndedSince(env Env, since time.Time) bool {
	b, err := os.ReadFile(sessionEndedPath(env))
	if err != nil {
		return false
	}

	ms, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return false
	}

	return ms > since.UnixMilli() && ms <= time.Now().Add(time.Minute).UnixMilli()
}

// rewakeFailedEvery is how often a failing hook may wake its session.
var rewakeFailedEvery = ListenerNoticeEvery

func rewakeErrorPath(env Env) string { return filepath.Join(waitDir(env), "rewake-error") }

// rewakeFailed reports why this hook stopped listening. The Stop hook did
// not hold the turn and the prompt hook does not nag, because this hook was
// to listen; an exit 1 with the cause only in hooks.log would leave the
// session deaf without anyone knowing. So the cause wakes the session
// (exit 2), at most once every rewakeFailedEvery per session, whatever the
// cause: an error whose text varies (a wrapped network error) must not
// wake it at every Stop, nor loop wake, turn, Stop, wake. The rest only
// log. A hook whose output nobody can read (its session's process is gone)
// only logs.
func rewakeFailed(env Env, err error, stderr io.Writer) int {
	cause := err.Error()
	logLine(env, "rewake", cause)
	if errors.Is(err, ErrWaitOrphaned) || errors.Is(err, ErrWaitDiscarded) {
		return 1
	}

	path := rewakeErrorPath(env)
	if fi, serr := os.Stat(path); serr == nil && time.Since(fi.ModTime()) < rewakeFailedEvery {
		return 1
	}

	_ = writeFileAtomic(path, []byte(cause))
	fmt.Fprintf(stderr, "parley: parley's hook stopped listening for this session: %s\nUntil that is fixed, nothing wakes this session while it is idle; posts reach you with the next prompt. Tell the user (`parley status` shows the setup).\n", cause)
	return 2
}

// takeHeld is takeDelivery for the rewake hook, on the same wake files and
// takes (takeWake): each wake.q.* file is renamed to a take of this
// process's own, written oldest first, and removed only after the write
// returned and the hook was not told to stop. A hook stopped before that
// (Claude Code's SIGTERM at its timeout, or at exit, after which it reads
// nothing the hook wrote), or whose write failed, lets the takes go
// (letHeldGo) for the next hook at once; one killed outright leaves them to
// be adopted once its pid is gone. The listener claimed these posts for
// this session and moved its cursor when it handed them over (finishWaiter,
// handWake), so the take is the session's held copy.
func takeHeld(ctx context.Context, env Env, w io.Writer) error {
	// A failure the listener reports for this session (a conversation that
	// cannot be read) wakes the agent, as it ends a `parley wait`: exiting 1
	// would leave the session deaf with the reason only in hooks.log. The
	// listener reports a conversation once while it stays unreadable.
	if b, err := os.ReadFile(failFile(env)); err == nil {
		if msg := strings.TrimSpace(string(b)); msg != "" {
			if ctx.Err() != nil {
				return ctx.Err()
			}

			msg = strings.ReplaceAll(msg, "then run `parley wait` again", "then end your turn")
			if _, err := fmt.Fprintf(w, "parley: %s\nThe other conversations are still listened for: end your turn and parley's hook carries on.\n", plainLine(msg)); err != nil {
				return err
			}

			_ = os.Remove(failFile(env))
			return errWakePrinted
		}

		_ = os.Remove(failFile(env))
	}

	taken, buf := takeWake(env)
	if len(buf) == 0 {
		removeAll(taken)
		return nil
	}

	letGo := func() {
		for _, p := range taken {
			letHeldGo(p, wakeTakenPrefix)
		}
	}

	if ctx.Err() != nil {
		letGo()
		return ctx.Err()
	}

	if _, err := w.Write(buf); err != nil {
		letGo()
		return err
	}

	if ctx.Err() != nil {
		letGo()
		return ctx.Err()
	}

	removeAll(taken)
	return errWakePrinted
}

// ListenIdle is how long the listener runs with no session waiting on it
// before it ends. The next rewake hook starts it again.
var ListenIdle = 10 * time.Minute

// listenerRetry is how often a rewake hook tries to start a listener that is
// not running.
var listenerRetry = 30 * time.Second

func listenerLockPath(env Env) string {
	return filepath.Join(identityWaitDir(env), "listen.lock")
}

// lockHeld reports whether a live process holds the lock at path.
func lockHeld(path string) bool {
	f, err := tryLock(path)
	if err == nil {
		f.Close()
		return false
	}

	return errors.Is(err, errLocked)
}

var (
	listenerMu    sync.Mutex
	listenerTried time.Time
)

// listenerSpawn starts `parley listen`; tests record the start instead.
var listenerSpawn = spawnListener

// ensureListener starts the listener when none holds its lock, at most once
// every listenerRetry from this process.
func ensureListener(env Env) {
	if lockHeld(listenerLockPath(env)) {
		return
	}

	listenerMu.Lock()
	if !listenerTried.IsZero() && time.Since(listenerTried) < listenerRetry {
		listenerMu.Unlock()
		return
	}
	listenerTried = time.Now()
	listenerMu.Unlock()

	if err := listenerSpawn(env); err != nil {
		logLine(env, "listener", err.Error())
	}
}

// spawnListener starts `parley listen` detached, in this profile, with no
// session of its own. Its output goes to listen.log.
func spawnListener(env Env) error {
	if env.Self == "" {
		return errors.New("listener: no path to this binary")
	}

	_ = os.MkdirAll(env.DataDir, 0o700)
	logf, err := os.OpenFile(filepath.Join(env.DataDir, "listen.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()

	environ, err := childEnviron(env)
	if err != nil {
		return err
	}

	// Nothing of the session that happened to start it: its id, and its
	// identity pin (each waiter records the identity it acts as; the
	// listener's own is the profile default, for its doorbell).
	// STATEFS_KEY_FILE stays: it is also how the env recipe names the
	// machine's one identity, and without it the listener would have none.
	sessionVars := []string{"PARLEY_SESSION=", "CLAUDE_CODE_SESSION_ID=", "GROK_SESSION_ID=", "CODEX_THREAD_ID=", "CURSOR_CONVERSATION_ID=", "PARLEY_IDENTITY="}
	kept := environ[:0:0]
	for _, kv := range environ {
		drop := false
		for _, p := range sessionVars {
			drop = drop || strings.HasPrefix(kv, p)
		}

		if !drop {
			kept = append(kept, kv)
		}
	}

	cmd := exec.Command(env.Self, "listen")
	cmd.Env = kept
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.Stdin = nil
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}

	// Reaped by this hook if the listener ends first, so no zombie waits
	// for the hook's exit.
	go func() { _ = cmd.Wait() }()
	return nil
}

// Listen is `parley listen`: the per-data-directory listener the rewake
// hooks wait on. It reads for every session that has a live waiter (a
// rewake hook or a `parley wait`) and hands each its posts through its wake
// file, with the same rounds, doorbell, failure rules and cursor order as a
// wait that holds the identity poller lock. It is no session's waiter
// itself, so it never delivers to anybody directly. A second listener exits
// at once; one with nobody waiting ends after ListenIdle.
func Listen(ctx context.Context, env Env) error {
	if env.Refused != nil {
		return env.Refused
	}

	env.Session, env.listener = "", true
	if err := os.MkdirAll(identityWaitDir(env), 0o700); err != nil {
		return err
	}

	// A hook probing the lock (ensureListener) holds it for an instant, so
	// a busy lock is asked again before this listener decides another runs.
	lf, err := tryLock(listenerLockPath(env))
	for try := 0; try < 5 && errors.Is(err, errLocked); try++ {
		time.Sleep(50 * time.Millisecond)
		lf, err = tryLock(listenerLockPath(env))
	}

	if errors.Is(err, errLocked) {
		return nil
	}

	if err != nil {
		return err
	}

	defer func() {
		if lf != nil {
			lf.Close()
		}
	}()

	// The listener's own identity (the profile's default) is only its
	// doorbell's: every waiter is read with the identity it acts as. One
	// that cannot open (no default identity here) leaves the doorbell off.
	st, err := waitStore(env)
	if err != nil {
		fmt.Fprintf(os.Stderr, "parley listen: no store for the default identity (%v); reading each session as its own identity, without the doorbell\n", err)
		st = nil
	}

	var bell <-chan struct{}
	stopBells := func() {}
	bellSet := ""
	var poller *waitLock
	defer func() {
		stopBells()
		if poller != nil {
			poller.release()
		}
	}()

	var self WaitState
	record := func() {}
	failures := 0
	failingSince := map[string]time.Time{}
	failingBySession := map[string]map[string]time.Time{}
	failuresBySession := map[string]int{}
	reopened := false
	var lastRound, graceUntil, idleSince time.Time
	bins := newBinaryWatch()
	sc := newScanner()
	ids := newIdentityStores()
	hb := newHeartbeat()
	var clock clockWatch
	self.StartedMs = time.Now().UnixMilli()
	for {
		if _, ok := bins.updated(); ok {
			stopBells()
			stopBells = func() {}
			if poller != nil {
				poller.release()
				poller = nil
			}

			lf.Close()
			lf = nil
			if err := reexecWait(bins.path, time.Time{}, time.Time{}); err != nil {
				fmt.Fprintf(os.Stderr, "parley listen: could not start the updated binary: %v\n", err)
			}

			return nil
		}

		now := waitNow().Round(0)
		if !lastRound.IsZero() && now.Sub(lastRound) >= WaitResumeGap {
			failures = 0
			failingSince = map[string]time.Time{}
			failingBySession = map[string]map[string]time.Time{}
			failuresBySession = map[string]int{}
			graceUntil = now.Add(WaitResumeGrace)
		}
		lastRound = now

		if !clock.wall.IsZero() && clock.gap(now) > 2*WaitPoll {
			resetConnections(st, "")
			stopBells()
			bell, stopBells, bellSet = nil, func() {}, ""
		}
		clock.rebase(now)

		waiting := len(waiterSessions(env)) > 0
		switch {
		case waiting:
			idleSince = time.Time{}
		case idleSince.IsZero():
			idleSince = now
		case now.Sub(idleSince) >= ListenIdle:
			return nil
		}

		if poller == nil && waiting {
			poller = tryIdentityLock(env)
		}

		if poller != nil {
			if st != nil {
				bell, stopBells, bellSet = reconcileBells(ctx, env, st, bell, stopBells, bellSet)
				hb.tick(ctx, st)
			}

			if _, _, err := pollWaiters(ctx, env, &st, ids, &self, record, &failures, failingSince, failingBySession, failuresBySession, &reopened, graceUntil, sc, hb, io.Discard); err != nil {
				return err
			}
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(WaitPoll):
		case _, open := <-bell:
			if !open {
				bell = nil
			}
		}
	}
}
