//go:build unix

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/store"
)

// stubSignal replaces the SIGTERM a waiter is sent with stop, and counts
// the calls. The hooks in these tests run in the test's own process.
func stubSignal(t *testing.T, stop func()) func() int {
	t.Helper()
	var mu sync.Mutex
	n := 0
	prev := signalWaiter
	signalWaiter = func(int) error {
		mu.Lock()
		n++
		mu.Unlock()
		stop()
		return nil
	}
	t.Cleanup(func() { signalWaiter = prev })
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// After /clear or /resume Claude Code discards a running background hook's
// result but leaves the hook running. parley's SessionEnd hook stops it, so
// the listener claims nothing more for the session: the next post stays
// behind the session's cursor, and a hook in the same session (a resume)
// delivers it. Without the stop the old hook takes the post and its wake is
// thrown away, and this test fails at the first exit.
func TestSessionEndStopsTheHookAndThePostStaysDeliverable(t *testing.T) {
	a, machine, other := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	goListen(t, machine)
	h := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the hook waits on the session")
	signalled := stubSignal(t, h.cancel)

	run(t, a, map[string]any{"hook_event_name": "SessionEnd", "session_id": a.Session, "reason": "clear"})
	if signalled() != 1 {
		t.Fatalf("SessionEnd signalled the hook %d times, want 1", signalled())
	}

	if c := h.exit(t, 5*time.Second); c != 0 || h.stderr.String() != "" {
		t.Fatalf("the stopped hook exits 0 quietly: %d %q", c, h.stderr.String())
	}

	before := cursorOf(a)
	postAs(t, other, "after the clear")
	time.Sleep(20 * WaitPoll)
	if cursorOf(a) != before {
		t.Fatal("the listener moved the cursor of a session whose hook was stopped")
	}

	if m := wakeFiles(t, a); len(m) != 0 {
		t.Fatalf("nothing was handed to the ended session: %v", m)
	}

	// The same session resumed: its SessionStart hook delivers the post.
	h2 := goRewake(t, a, "SessionStart")
	if c := h2.exit(t, 5*time.Second); c != 2 || strings.Count(h2.stderr.String(), "after the clear") != 1 {
		t.Fatalf("the resumed session's hook delivers it once: %d %q", c, h2.stderr.String())
	}

	// A hook that started after a SessionEnd began is a new start's, and
	// is left alone.
	h3 := goRewake(t, a, "SessionStart")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the next hook waits")
	endRewakeWaiter(a, time.Now().Add(-time.Hour))
	if signalled() != 1 || !h3.running() {
		t.Fatalf("a hook newer than the SessionEnd was stopped (%d signals)", signalled())
	}
}

// A `parley wait` is the agent's own background task: SessionEnd leaves it.
func TestSessionEndLeavesAParleyWait(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	if err := os.MkdirAll(waitDir(a), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := writeJSONFile(waitFile(a), WaitState{PID: os.Getpid(), StartedMs: time.Now().Add(-time.Minute).UnixMilli()}); err != nil {
		t.Fatal(err)
	}

	signalled := stubSignal(t, func() {})
	endRewakeWaiter(a, time.Now())
	if signalled() != 0 {
		t.Fatal("SessionEnd stopped a parley wait")
	}
}

// The hook listens only in the interactive terminal CLI, and only on a
// Claude Code new enough to run it in the background where the version is
// known. Everywhere else it exits 0 at once and nothing defers to it, so a
// foreground run cannot hold the Stop.
func TestTheHookListensOnlyInTheTerminalCLI(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	withHook := a
	withHook.Rewake = true
	for _, ep := range []string{"", "claude-desktop", "claude-vscode", "sdk-ts", "sdk-cli"} {
		t.Setenv("CLAUDE_CODE_ENTRYPOINT", ep)
		if c := goRewake(t, a, "Stop").exit(t, 2*time.Second); c != 0 {
			t.Fatalf("entrypoint %q: the hook exits %d, want 0 at once", ep, c)
		}

		if rewakeFor(withHook, true) || RewakeShell(a) {
			t.Fatalf("entrypoint %q: something defers to a hook that does not listen", ep)
		}
	}

	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("CLAUDE_CODE_EXECPATH", "/u/.local/share/claude/versions/2.1.200")
	if c := goRewake(t, a, "Stop").exit(t, 2*time.Second); c != 0 || rewakeFor(withHook, true) {
		t.Fatalf("a Claude Code older than %s: exit %d, deferred to %v", RewakeMinClaude, c, rewakeFor(withHook, true))
	}

	// A payload that is not Claude Code's is refused, as the Stop hook
	// refuses to defer for it.
	t.Setenv("CLAUDE_CODE_EXECPATH", "/u/.local/share/claude/versions/2.1.332")
	in, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": a.Session, "turn_id": "t1"})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	if c := RewakeHook(ctx, Env{DataDir: a.DataDir, IdentityPath: a.IdentityPath}, bytes.NewReader(in), &bytes.Buffer{}); c != 0 || time.Since(start) > time.Second {
		t.Fatalf("a Codex payload: exit %d after %s, want 0 at once", c, time.Since(start))
	}

	h := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "a current cli listens")
	if !rewakeFor(withHook, true) {
		t.Fatal("a current cli defers to the hook")
	}

	// SIGTERM (here its cancel) ends it with exit 0, nothing written and
	// nothing logged: not exit 1 with "context canceled".
	h.cancel()
	if c := h.exit(t, 5*time.Second); c != 0 || h.stderr.String() != "" {
		t.Fatalf("a stopped hook exits 0 quietly: %d %q", c, h.stderr.String())
	}

	if b, _ := os.ReadFile(filepath.Join(a.DataDir, "hooks.log")); strings.Contains(string(b), "context canceled") {
		t.Fatalf("a stopped hook logged an error: %s", b)
	}
}

// A hook that cannot listen says why: the Stop hook did not hold the turn
// because this hook was to listen, so an exit 1 with the cause only in
// hooks.log would leave the session deaf. At most one such wake per
// session every rewakeFailedEvery, whatever the cause: an error whose text
// varies must not wake the session at every Stop. The rest only log.
func TestAHookThatCannotListenSaysSoOnce(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	good := waitStore
	t.Cleanup(func() { waitStore = good })
	fail := func(msg string) {
		waitStore = func(Env) (store.Store, error) { return nil, errors.New(msg) }
	}

	fail("no store here")
	h := goRewake(t, a, "Stop")
	if c := h.exit(t, 5*time.Second); c != 2 || !strings.Contains(h.stderr.String(), "stopped listening for this session: no store here") {
		t.Fatalf("the cause wakes the session: %d %q", c, h.stderr.String())
	}

	for _, cause := range []string{"no store here", "dial tcp 10.0.0.7:443: i/o timeout (try 2)"} {
		fail(cause)
		h = goRewake(t, a, "Stop")
		if c := h.exit(t, 5*time.Second); c != 1 || h.stderr.String() != "" {
			t.Fatalf("%q within the limit is quiet: %d %q", cause, c, h.stderr.String())
		}
	}

	if b, _ := os.ReadFile(filepath.Join(a.DataDir, "hooks.log")); !strings.Contains(string(b), "i/o timeout (try 2)") {
		t.Fatal("a quiet failure is still logged")
	}

	// A hook that listens in between does not reset the limit.
	waitStore = good
	h = goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "a hook that can listen claims the session")
	h.cancel()
	h.exit(t, 5*time.Second)
	fail("another cause")
	if c := goRewake(t, a, "Stop").exit(t, 5*time.Second); c != 1 {
		t.Fatalf("a failure after a clean hook, within the limit, exits %d, want 1", c)
	}

	old := time.Now().Add(-rewakeFailedEvery - time.Minute)
	if err := os.Chtimes(rewakeErrorPath(a), old, old); err != nil {
		t.Fatal(err)
	}

	h = goRewake(t, a, "Stop")
	if c := h.exit(t, 5*time.Second); c != 2 || !strings.Contains(h.stderr.String(), "another cause") {
		t.Fatalf("after the limit a failure wakes again: %d %q", c, h.stderr.String())
	}
}

// Where the SIGTERM cannot be sent (`ps` refused under a macOS seatbelt or
// missing, or Windows), SessionEnd still stops the hook: it marks the
// session ended, and the hook, which started before that, exits 0 without
// taking. A post after the /clear stays behind the cursor and is delivered
// once on resume. Removing the hook's check of the marker fails this test.
func TestSessionEndStopsTheHookWithoutASignal(t *testing.T) {
	a, machine, other := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	prev := signalWaiter
	signalWaiter = func(int) error { return errors.New("ps: operation not permitted") }
	t.Cleanup(func() { signalWaiter = prev })

	goListen(t, machine)
	h := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the hook waits on the session")
	before := cursorOf(a)
	run(t, a, map[string]any{"hook_event_name": "SessionEnd", "session_id": a.Session, "reason": "clear"})
	if c := h.exit(t, 5*time.Second); c != 0 || h.stderr.String() != "" {
		t.Fatalf("the hook exits 0 quietly on the ended marker: %d %q", c, h.stderr.String())
	}

	if b, _ := os.ReadFile(filepath.Join(a.DataDir, "hooks.log")); !strings.Contains(string(b), "operation not permitted") {
		t.Fatal("the failed signal is logged")
	}

	postAs(t, other, "after the clear")
	time.Sleep(20 * WaitPoll)
	if cursorOf(a) != before {
		t.Fatal("the listener moved the cursor of a session whose hook was stopped")
	}

	if m := wakeFiles(t, a); len(m) != 0 {
		t.Fatalf("nothing was handed to the ended session: %v", m)
	}

	// The resumed session's hook started after the marker: it delivers the
	// post once, and claiming the session clears the marker.
	h2 := goRewake(t, a, "SessionStart")
	if c := h2.exit(t, 5*time.Second); c != 2 || strings.Count(h2.stderr.String(), "after the clear") != 1 {
		t.Fatalf("the resumed session's hook delivers it once: %d %q", c, h2.stderr.String())
	}

	if _, err := os.Stat(sessionEndedPath(a)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a newer hook that claims the session clears the marker: %v", err)
	}
}

// The marker stops only a hook that started before it, also when the hook
// is about to take a wake: the older hook takes nothing (the copy goes to
// the terminal, handOverEnded), and a hook started afterwards for the same
// session listens on.
func TestTheEndedMarkerStopsOnlyOlderHooks(t *testing.T) {
	a, machine, _ := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	h := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the hook waits")
	if err := markSessionEnded(a, time.Now().Add(time.Millisecond)); err != nil {
		t.Fatal(err)
	}

	if err := writeWake(a, "[issues] handed over before the end\n"); err != nil {
		t.Fatal(err)
	}

	if c := h.exit(t, 5*time.Second); c != 0 || h.stderr.String() != "" {
		t.Fatalf("the older hook takes nothing: %d %q", c, h.stderr.String())
	}

	if m := wakeFiles(t, machine); len(m) != 1 {
		t.Fatalf("its copy went to the terminal: %v", m)
	}

	time.Sleep(5 * time.Millisecond)
	h2 := goRewake(t, a, "SessionStart")
	waitUntil(t, func() bool { return hookWaiting(a) }, "a hook started after the marker listens")
	time.Sleep(time.Second)
	if !h2.running() {
		t.Fatalf("the marker stopped a newer hook: %q", h2.stderr.String())
	}

	// A marker dated well ahead (the clock went back) silences nobody.
	if err := markSessionEnded(a, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if sessionEndedSince(a, time.Now()) {
		t.Fatal("a marker an hour ahead was honoured")
	}
}

// pauseOnce makes roundPause stop the listener once, before it takes the
// delivery lock of sid's waiter in a round that read rows for it.
func pauseOnce(t *testing.T, sid string) (paused <-chan struct{}, resume func()) {
	t.Helper()
	p, r := make(chan struct{}), make(chan struct{})
	var once sync.Once
	roundPause = func(s string, rows int) {
		if s != sid || rows == 0 {
			return
		}

		once.Do(func() {
			close(p)
			select {
			case <-r:
			case <-time.After(10 * time.Second):
			}
		})
	}
	var ro sync.Once
	t.Cleanup(func() { ro.Do(func() { close(r) }); roundPause = nil })
	return p, func() { ro.Do(func() { close(r) }) }
}

// A listener round lists its waiters once and hands them their posts up
// to a poll later. A hook that ends in between (here: SessionEnd after the
// round read the post, before it took the session's delivery lock) is
// handed nothing: finishWaiter looks again under the locks, so no claim is
// made and no cursor moves. The post stays behind the cursor, and a resume
// delivers it once. Without the recheck the round claims the post for the
// ended session and leaves its copy where nobody takes it.
func TestARoundDoesNotHandAPostToAHookThatEnded(t *testing.T) {
	a, machine, other := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	paused, resume := pauseOnce(t, a.Session)
	goListen(t, machine)
	h := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the hook waits on the session")
	stubSignal(t, h.cancel)
	before := cursorOf(a)
	postAs(t, other, "read before the end")
	select {
	case <-paused:
	case <-time.After(10 * time.Second):
		t.Fatal("the listener never read the post")
	}

	run(t, a, map[string]any{"hook_event_name": "SessionEnd", "session_id": a.Session, "reason": "clear"})
	if c := h.exit(t, 5*time.Second); c != 0 || h.stderr.String() != "" {
		t.Fatalf("the ended hook exits 0 quietly: %d %q", c, h.stderr.String())
	}

	resume()
	time.Sleep(10 * WaitPoll)
	if cursorOf(a) != before {
		t.Fatal("the round moved the cursor of a session whose hook ended")
	}

	if m := wakeFiles(t, a); len(m) != 0 {
		t.Fatalf("the round handed the ended session a post: %v", m)
	}

	h2 := goRewake(t, a, "SessionStart")
	if c := h2.exit(t, 5*time.Second); c != 2 || strings.Count(h2.stderr.String(), "read before the end") != 1 {
		t.Fatalf("the resumed session's hook delivers it once: %d %q", c, h2.stderr.String())
	}
}

// The last window: the round looked again before the session ended, so it
// claims the post, writes the session's copy and moves its cursor; the
// session ends before the hook takes the copy. The hook, which then sees
// the end, hands the copy to the terminal: a terminal wait prints it once,
// a later terminal wait does not print it again, and a resume of the
// session delivers nothing extra. Without the handover the copy stays in
// the ended session's files.
func TestAPostInFlightAtTheEndGoesToTheTerminalOnce(t *testing.T) {
	a, machine, other := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	prev := signalWaiter
	signalWaiter = func(int) error { return errors.New("ps: operation not permitted") }
	t.Cleanup(func() { signalWaiter = prev })

	var once sync.Once
	rechecked = func(sid string) {
		if sid == a.Session {
			once.Do(func() { endRewakeWaiter(a, time.Now()) })
		}
	}
	t.Cleanup(func() { rechecked = nil })

	goListen(t, machine)
	h := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the hook waits on the session")
	postAs(t, other, "in flight at the end")
	if c := h.exit(t, 10*time.Second); c != 0 || h.stderr.String() != "" {
		t.Fatalf("the ended hook takes nothing itself: %d %q", c, h.stderr.String())
	}

	if m := wakeFiles(t, a); len(m) != 0 {
		t.Fatalf("the copy was left in the ended session: %v", m)
	}

	if m := wakeFiles(t, machine); len(m) != 1 {
		t.Fatalf("the terminal holds the copy, once: %v", m)
	}

	var out bytes.Buffer
	select {
	case err := <-goWait(t, machine, time.Minute, &out):
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the terminal wait did not print the handed-over post")
	}

	got := out.String()
	if strings.Count(got, "in flight at the end") != 1 || !strings.Contains(got, "handed over from session "+a.Session) || strings.Contains(got, "parley's hook keeps listening") {
		t.Fatalf("the terminal prints it once, says where it came from, with its own trailer: %q", got)
	}

	var again bytes.Buffer
	if err := <-goWait(t, machine, time.Second, &again); err != nil || strings.Contains(again.String(), "in flight at the end") {
		t.Fatalf("a later terminal wait does not print it again: %v %q", err, again.String())
	}

	rewakeLifetime = 500 * time.Millisecond
	h2 := goRewake(t, a, "SessionStart")
	if c := h2.exit(t, 5*time.Second); c != 0 || h2.stderr.String() != "" {
		t.Fatalf("a resume delivers nothing extra: %d %q", c, h2.stderr.String())
	}
}

// One identity's posts never go to another's terminal: a session pinned to
// another identity keeps its copies for a resume, and says so in the log.
// The profile's own identity's copies go to the terminal.
func TestTheHandoverKeepsToTheSessionsIdentity(t *testing.T) {
	a, machine, _ := rewakeSetup(t)
	other := a
	other.IdentityPath = filepath.Join(t.TempDir(), "identity")
	body := "[issues] post.comment x (01M8MMPYSBNPSEQDEG2543KHWK) @0: kept for a resume\n1 new posts. Handle them; parley's hook keeps listening for this session (no `parley wait` needed).\n"
	if err := writeWake(other, body); err != nil {
		t.Fatal(err)
	}

	handOverEnded(other, machine, func() {})
	if m := wakeFiles(t, other); len(m) != 1 {
		t.Fatalf("another identity's copy stays in the session: %v", m)
	}

	if m := wakeFiles(t, machine); len(m) != 0 {
		t.Fatalf("another identity's copy went to the terminal: %v", m)
	}

	if b, _ := os.ReadFile(filepath.Join(a.DataDir, "hooks.log")); !strings.Contains(string(b), "left in") {
		t.Fatal("the left copy is logged")
	}

	handOverEnded(a, machine, func() {})
	if m := wakeFiles(t, a); len(m) != 0 {
		t.Fatalf("the profile identity's copy left the session: %v", m)
	}

	m := wakeFiles(t, machine)
	if len(m) != 1 {
		t.Fatalf("the terminal holds it: %v", m)
	}

	b, _ := os.ReadFile(filepath.Join(waitDir(machine), m[0]))
	if got := string(b); !strings.HasPrefix(got, "parley: handed over from session "+a.Session) || !strings.HasSuffix(got, wakeTrailer(machine, 1)) || strings.Count(got, "kept for a resume") != 1 {
		t.Fatalf("the terminal's copy: %q", got)
	}
}
