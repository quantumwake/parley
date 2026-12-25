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
)

// rewakeSetup is one Claude Code session (a) that follows "issues", the
// identity's machine env for the listener, and another identity to post
// as. The process looks like an interactive Claude Code, the hook's stderr
// counts as heard, and the hook never spawns a real listener.
func rewakeSetup(t *testing.T) (a, machine, other Env) {
	t.Helper()
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	for _, k := range []string{"GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "KAS_SESSION_ID", "PARLEY_SESSION", "CLAUDE_CODE_SESSION_ID", "PARLEY_PROFILE", "PARLEY_IDENTITY", "CLAUDE_CODE_EXECPATH"} {
		t.Setenv(k, "")
	}

	s, person := sessions(t, "aaaaaaaa-1111")
	a = s["aaaaaaaa-1111"]
	follow(t, a, "issues")
	if err := Join(context.Background(), person, "issues", "full", "all", "", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	withWaitStore(t, a)
	prevDeliver, prevSpawn, prevLife, prevIdle := rewakeCanDeliver, listenerSpawn, rewakeLifetime, ListenIdle
	rewakeCanDeliver = func(Env) error { return nil }
	listenerSpawn = func(Env) error { return nil }
	t.Cleanup(func() {
		rewakeCanDeliver, listenerSpawn, rewakeLifetime, ListenIdle = prevDeliver, prevSpawn, prevLife, prevIdle
	})

	machine = a
	machine.Session = ""
	return a, machine, person
}

// goListen runs the listener until the test ends.
func goListen(t *testing.T, env Env) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Listen(ctx, env) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Errorf("the listener did not stop within 5s")
		}
	})
	waitUntil(t, func() bool { return lockHeld(listenerLockPath(env)) }, "the listener holds its lock")
}

// lockedBuffer is a bytes.Buffer safe to read while a hook writes it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type hookRun struct {
	code   chan int
	stderr *lockedBuffer
	cancel context.CancelFunc
}

// goRewake starts `parley hook rewake` for env's session on event.
func goRewake(t *testing.T, env Env, event string) *hookRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h := &hookRun{code: make(chan int, 1), stderr: &lockedBuffer{}, cancel: cancel}
	in, _ := json.Marshal(map[string]any{"hook_event_name": event, "session_id": env.Session, "cwd": t.TempDir()})
	stopped := make(chan struct{})
	go func() {
		h.code <- RewakeHook(ctx, Env{DataDir: env.DataDir, IdentityPath: env.IdentityPath}, bytes.NewReader(in), h.stderr)
		close(stopped)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Errorf("the rewake hook did not return within 5s of its cancel")
		}
	})
	return h
}

func (h *hookRun) exit(t *testing.T, within time.Duration) int {
	t.Helper()
	select {
	case c := <-h.code:
		h.code <- c
		return c
	case <-time.After(within):
		t.Fatalf("the rewake hook did not exit within %s; stderr %q", within, h.stderr.String())
		return -1
	}
}

func (h *hookRun) running() bool {
	select {
	case c := <-h.code:
		h.code <- c
		return false
	default:
		return true
	}
}

func hookWaiting(env Env) bool {
	w, ok := readWaitState(waitFile(env))
	return waitHeld(waitDir(env)) && ok && w.Rewake
}

func postAs(t *testing.T, who Env, text string) {
	t.Helper()
	if err := Post(context.Background(), who, "issues", "question", text, "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
}

func cursorOf(env Env) int64 {
	if st, ok := readSession(env, "issues"); ok {
		return st.Cursor
	}

	return -1
}

// A session that never armed, or disarmed, is not listened for: the hook
// returns 0 at once and takes nothing. Its host is still recorded.
func TestRewakeHookExitsAtOnceUnlessArmed(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	if c := goRewake(t, a, "Stop").exit(t, 2*time.Second); c != 0 {
		t.Fatalf("an unset session exits %d, want 0", c)
	}

	if !RewakeHost(a) {
		t.Fatal("the hook records that this session's host runs it")
	}

	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	if err := writeMarker(disarmedPath(a)); err != nil {
		t.Fatal(err)
	}

	if c := goRewake(t, a, "Stop").exit(t, 2*time.Second); c != 0 {
		t.Fatalf("a disarmed session exits %d, want 0", c)
	}
}

// Under claude -p or the SDK an asyncRewake hook blocks the stop, so it
// does nothing there.
func TestRewakeHookDoesNothingOutsideAnInteractiveClaude(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	if c := goRewake(t, a, "Stop").exit(t, 2*time.Second); c != 0 {
		t.Fatalf("under -p the hook exits %d, want 0", c)
	}

	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("GROK_SESSION_ID", "g1")
	if c := goRewake(t, a, "Stop").exit(t, 2*time.Second); c != 0 {
		t.Fatalf("Grok running Claude's hooks exits %d, want 0", c)
	}
}

// The worked example: an idle armed session is woken by a post, through the
// listener, exactly once; the next hook wakes it for the next post only.
func TestAnIdleSessionIsWokenOncePerPost(t *testing.T) {
	a, machine, other := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	goListen(t, machine)
	h := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the hook waits on the session")

	// A running hook is a live waiter: posts addressed to this seat are left
	// to it by the terminal (handled.go seatLive), and the Stop hook defers.
	waitUntil(t, func() bool { return WaitLive(a) && seatLive(machine, a.Session) }, "the hook's session is live")

	postAs(t, other, "first post")
	if c := h.exit(t, 5*time.Second); c != 2 {
		t.Fatalf("a post exits %d, want 2 (the wake); stderr %q", c, h.stderr.String())
	}

	got := h.stderr.String()
	if strings.Count(got, "first post") != 1 || !strings.Contains(got, "parley's hook keeps listening") {
		t.Fatalf("the wake carries the post once and no re-arm: %q", got)
	}

	if m, _ := filepath.Glob(wakeFile(a) + "*"); len(m) != 0 {
		t.Fatalf("no copy left once delivered: %v", m)
	}

	// The listener served only the session's waiter: it is no waiter
	// itself, so the terminal's waiter files were never written.
	if _, err := os.Stat(waitDir(machine)); err == nil {
		t.Fatalf("the listener acted as the terminal's waiter: %s exists", waitDir(machine))
	}

	h2 := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the next hook waits")
	postAs(t, other, "second post")
	if c := h2.exit(t, 5*time.Second); c != 2 {
		t.Fatalf("the second post exits %d, want 2", c)
	}

	if got := h2.stderr.String(); !strings.Contains(got, "second post") || strings.Contains(got, "first post") {
		t.Fatalf("the second wake carries only the second post: %q", got)
	}
}

// Posts made while no hook listens (during a turn, or after a hook ran out)
// stay behind the session's cursor: the listener does not take them for a
// session with no waiter, and the next hook delivers them at once.
func TestPostsWithNoHookWaitForTheNextOne(t *testing.T) {
	a, machine, other := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	goListen(t, machine)
	rewakeLifetime = 300 * time.Millisecond
	h := goRewake(t, a, "Stop")
	if c := h.exit(t, 5*time.Second); c != 0 || h.stderr.String() != "" {
		t.Fatalf("a hook that runs out exits 0 quietly: %d %q", c, h.stderr.String())
	}

	before := cursorOf(a)
	postAs(t, other, "while nobody listens")
	time.Sleep(20 * WaitPoll)
	if cursorOf(a) != before {
		t.Fatal("the listener moved the cursor of a session with no waiter")
	}

	if m, _ := filepath.Glob(wakeFile(a) + "*"); len(m) != 0 {
		t.Fatalf("nothing was handed to a session with no waiter: %v", m)
	}

	rewakeLifetime = time.Minute
	h2 := goRewake(t, a, "Stop")
	if c := h2.exit(t, 5*time.Second); c != 2 || !strings.Contains(h2.stderr.String(), "while nobody listens") {
		t.Fatalf("the next hook delivers it: %d %q", c, h2.stderr.String())
	}
}

// The listener is nobody's waiter: it does not consume the terminal's
// cursor, and it ends once nobody has waited on it for ListenIdle.
func TestTheListenerIsNoWaiterAndEndsWhenIdle(t *testing.T) {
	_, machine, other := rewakeSetup(t)
	terminal := machine
	before := cursorOf(terminal)
	ListenIdle = 300 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Listen(ctx, machine) }()
	postAs(t, other, "for the terminal")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an idle listener did not end")
	}

	if cursorOf(terminal) != before {
		t.Fatal("the listener moved the terminal's cursor")
	}

	if _, err := os.Stat(wakeFile(terminal)); err == nil {
		t.Fatal("the listener handed the terminal a wake")
	}
}

// One listener per session: a newer hook replaces the older, which exits 0
// with nothing written, and the post goes to the newer one only.
func TestANewerHookReplacesTheOlder(t *testing.T) {
	a, machine, other := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	goListen(t, machine)
	old := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the first hook waits")
	pid := func() int64 { w, _ := readWaitState(waitFile(a)); return w.StartedMs }
	first := pid()
	newer := goRewake(t, a, "Stop")
	if c := old.exit(t, 5*time.Second); c != 0 || old.stderr.String() != "" {
		t.Fatalf("the replaced hook exits 0 quietly: %d %q", c, old.stderr.String())
	}

	waitUntil(t, func() bool { return hookWaiting(a) && pid() != first }, "the newer hook holds the session")
	postAs(t, other, "for the newer hook")
	if c := newer.exit(t, 5*time.Second); c != 2 || strings.Count(newer.stderr.String(), "for the newer hook") != 1 {
		t.Fatalf("the newer hook wakes once: %d %q", c, newer.stderr.String())
	}
}

// A background `parley wait` and the hook never both deliver: the hook
// takes the session from the wait, which says so and prints no post; and a
// wait started later takes it from the hook, which delivers nothing.
func TestTheHookAndABackgroundWaitHandOver(t *testing.T) {
	a, machine, other := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	goListen(t, machine)
	var waitOut lockedBuffer
	waitDone := goWait(t, a, time.Minute, &waitOut)
	waitUntil(t, func() bool { return waitHeld(waitDir(a)) }, "the wait holds the session")
	h := goRewake(t, a, "Stop")
	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait did not hand over to the hook")
	}

	if got := waitOut.String(); !strings.Contains(got, "parley's hook now listens") || !strings.Contains(got, "Do not start `parley wait` again") {
		t.Fatalf("the replaced wait says the hook took over: %q", got)
	}

	waitUntil(t, func() bool { return hookWaiting(a) }, "the hook holds the session")
	postAs(t, other, "hook delivers this")
	if c := h.exit(t, 5*time.Second); c != 2 || strings.Count(h.stderr.String(), "hook delivers this") != 1 {
		t.Fatalf("the hook delivers once: %d %q", c, h.stderr.String())
	}

	if strings.Contains(waitOut.String(), "hook delivers this") {
		t.Fatal("the replaced wait delivered the post too")
	}

	h2 := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "a new hook holds the session")
	var laterOut lockedBuffer
	laterDone := goWait(t, a, time.Minute, &laterOut)
	if c := h2.exit(t, 5*time.Second); c != 0 || h2.stderr.String() != "" {
		t.Fatalf("a hook replaced by a wait exits 0 quietly: %d %q", c, h2.stderr.String())
	}

	waitUntil(t, func() bool { w, ok := readWaitState(waitFile(a)); return waitHeld(waitDir(a)) && ok && !w.Rewake }, "the wait holds the session")
	postAs(t, other, "wait delivers this")
	select {
	case err := <-laterDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the later wait did not wake")
	}

	if got := laterOut.String(); strings.Count(got, "wait delivers this") != 1 {
		t.Fatalf("the wait delivers once: %q", got)
	}
}

// A hook told to stop (SIGTERM: Claude Code's timeout or exit) before its
// write landed lets its take go; so does one whose write failed. The next
// take writes it, with any later wake, oldest first, and only then removes
// them.
func TestAStoppedHookKeepsTheTakenWake(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	if err := writeWake(a, "[issues] a post\n"); err != nil {
		t.Fatal(err)
	}

	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if err := takeHeld(stopped, a, &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a stopped take answers its stop: %v", err)
	}

	if m := wakeFiles(t, a); len(m) != 1 || !strings.HasPrefix(m[0], wakeTakenPrefix+"0.") {
		t.Fatalf("the take is let go for the next hook: %v", m)
	}

	if err := takeHeld(context.Background(), a, failWriter{}); err == nil || errors.Is(err, errWakePrinted) {
		t.Fatalf("a failed write is an error: %v", err)
	}

	if err := writeWake(a, "[issues] a later post\n"); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := takeHeld(context.Background(), a, &out); !errors.Is(err, errWakePrinted) {
		t.Fatalf("the next take delivers: %v", err)
	}

	if got := out.String(); got != "[issues] a post\n[issues] a later post\n" {
		t.Fatalf("both, oldest first, once each: %q", got)
	}

	if m := wakeFiles(t, a); len(m) != 0 {
		t.Fatalf("no copy left after the write: %v", m)
	}
}

// wakeFiles lists a seat's wake files of any kind.
func wakeFiles(t *testing.T, env Env) []string {
	t.Helper()
	entries, _ := os.ReadDir(waitDir(env))
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "wake") {
			out = append(out, e.Name())
		}
	}

	return out
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

// With the rewake hook installed, an armed session's Stop is not held: the
// hook starting beside it wakes the session with the same posts. Without
// the hook, or unarmed, the Stop still hands the posts over.
func TestStopDefersToTheRewakeHookWhenArmed(t *testing.T) {
	a, _, other := rewakeSetup(t)
	stop := map[string]any{"hook_event_name": "Stop", "session_id": a.Session}
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	postAs(t, other, "question for a")
	withHook := a
	withHook.Rewake = true
	if o := run(t, withHook, stop); o.Decision == "block" {
		t.Fatalf("an armed session with the hook is not held: %+v", o)
	}

	before := cursorOf(a)
	if o := run(t, a, stop); o.Decision != "block" || !strings.Contains(o.Reason, "question for a") {
		t.Fatalf("without the hook the Stop hands the posts over: %+v (cursor %d)", o, before)
	}
}

// The session is told to arm once, not to run `parley wait`, when the hook
// is installed and Claude Code is interactive; under -p it is told to wait.
func TestGuidanceNamesTheHookOnlyWhereItRuns(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	start := map[string]any{"hook_event_name": "SessionStart", "session_id": a.Session}
	withHook := a
	withHook.Rewake = true
	got := run(t, withHook, start).AdditionalContext
	if !strings.Contains(got, "run `parley arm` once") || strings.Contains(got, "wait -timeout") {
		t.Fatalf("with the hook: %q", got)
	}

	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	got = run(t, withHook, start).AdditionalContext
	if !strings.Contains(got, "parley wait -timeout "+ClaudeWaitTimeout) {
		t.Fatalf("under -p: %q", got)
	}
}

// hooks/hooks.json installs the rewake hook on SessionStart and Stop with
// the timeout the hook's lifetime is measured against, and tells the
// synchronous hooks it is there.
func TestHooksJSONInstallsTheRewakeHook(t *testing.T) {
	b, err := os.ReadFile("../../hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}

	var spec struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command     string `json:"command"`
				AsyncRewake bool   `json:"asyncRewake"`
				Timeout     int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}

	for _, event := range []string{"SessionStart", "Stop"} {
		var rewake, sync int
		for _, g := range spec.Hooks[event] {
			for _, h := range g.Hooks {
				switch {
				case strings.HasSuffix(h.Command, "parley hook rewake"):
					rewake++
					if !h.AsyncRewake || h.Timeout != RewakeTimeout {
						t.Fatalf("%s rewake hook: asyncRewake %v timeout %d, want true %d", event, h.AsyncRewake, h.Timeout, RewakeTimeout)
					}
				case strings.HasSuffix(h.Command, "parley hook --rewake"):
					sync++
				}
			}
		}

		if rewake != 1 || sync != 1 {
			t.Fatalf("%s: %d rewake hooks and %d synchronous hooks told of it, want 1 and 1", event, rewake, sync)
		}
	}

	if time.Duration(RewakeTimeout)*time.Second-rewakeLifetime < time.Minute {
		t.Fatal("the hook ends at least a minute before Claude Code's timeout")
	}

	if RewakeTimeout*1000 > 1<<31-1 {
		t.Fatal("a Claude Code timer holds at most 2^31-1 ms")
	}
}

// A poller that opened the wake file just before the hook renamed it
// writes into the taken file afterwards. An empty taken file is therefore
// left while it is young, and what lands in it is delivered by a later take.
func TestAnEmptyTakenWakeIsLeftWhileItSettles(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	if err := os.MkdirAll(waitDir(a), 0o700); err != nil {
		t.Fatal(err)
	}

	late := wakeFile(a) + ".taking.00000000000000000001"
	if err := os.WriteFile(late, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := takeHeld(context.Background(), a, &bytes.Buffer{}); err != nil {
		t.Fatalf("nothing to deliver yet: %v", err)
	}

	if _, err := os.Stat(late); err != nil {
		t.Fatal("a young empty taken wake was removed: the poller's write into it would be lost")
	}

	if err := os.WriteFile(late, []byte("[issues] landed late\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := takeHeld(context.Background(), a, &out); !errors.Is(err, errWakePrinted) || out.String() != "[issues] landed late\n" {
		t.Fatalf("the late write is delivered: %v %q", err, out.String())
	}
}

// A conversation the listener cannot read wakes the session with why, as it
// ends a `parley wait`, instead of the hook exiting 1 and leaving the
// session deaf with the reason only in hooks.log.
func TestAFailureTheListenerReportsWakesTheSession(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	h := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the hook waits")
	if err := os.WriteFile(failFile(a), []byte("wait: cannot read secret: HTTP 403"), 0o600); err != nil {
		t.Fatal(err)
	}

	if c := h.exit(t, 5*time.Second); c != 2 || !strings.Contains(h.stderr.String(), "cannot read secret") {
		t.Fatalf("the failure is a wake: %d %q", c, h.stderr.String())
	}

	if _, err := os.Stat(failFile(a)); err == nil {
		t.Fatal("the failure was delivered and is gone")
	}
}

// A session that ran interactively and continues under -p loses its
// marker, so nothing there tells the agent the hook listens.
func TestTheHookMarkerGoesWhereTheHookCannotListen(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	goRewake(t, a, "Stop").cancel()
	waitUntil(t, func() bool { return RewakeHost(a) }, "the interactive run records the host")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	if c := goRewake(t, a, "Stop").exit(t, 2*time.Second); c != 0 {
		t.Fatalf("under -p the hook exits %d", c)
	}

	if RewakeHost(a) || hookListens(a) {
		t.Fatal("under -p the marker is gone and no wait is told the hook listens")
	}
}

// The Stop hold and the guidance assume the hook only where the hook itself
// would run: a shell that carries another host's session id is not one.
func TestRewakeForNeedsTheHookToRun(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	a.Rewake = true
	if !rewakeFor(a, true) {
		t.Fatal("interactive Claude Code with the hook")
	}

	t.Setenv("CODEX_THREAD_ID", "c1")
	if rewakeFor(a, true) {
		t.Fatal("the hook exits 0 at once here, so nothing may defer to it")
	}
}

// Too old for the directory: an armed session's rewake hook does not
// listen. It exits 0 at once and sends nothing; the prompt hook tells the
// agent why.
func TestTheRewakeHookDoesNotListenWhenTooOld(t *testing.T) {
	a, _, _ := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	floorWorld(t, "0.9.2")
	dir, srv := newFloorDir(t, "")
	env := Env{DataDir: a.DataDir, IdentityPath: a.IdentityPath, Directory: srv.URL}
	writeFloor(t, env, srv.URL, "0.10.0", time.Minute)
	in, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": a.Session, "cwd": t.TempDir()})
	code := make(chan int, 1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { code <- RewakeHook(ctx, env, bytes.NewReader(in), &lockedBuffer{}) }()
	select {
	case c := <-code:
		if c != 0 {
			t.Fatalf("exit %d, want 0", c)
		}
	case <-time.After(2 * time.Second):
		cancel()
		<-code
		t.Fatal("an armed session too old for its directory listens")
	}

	if dir.hits.Load() != 0 {
		t.Fatalf("the hook sent %d requests", dir.hits.Load())
	}
}
