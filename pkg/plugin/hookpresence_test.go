package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/agentaccess"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/scope"
)

// TestMain keeps every test in this package from starting a real detached
// ping: an Env built by EnvFromProcess names the test binary as Self, and
// spawning it would run the suite again in the background. Nor does any test
// read the machine's own Codex rollouts; one that needs them makes its own.
func TestMain(m *testing.M) {
	// Run as another process by TestTheHandledLockExcludesAnotherProcess:
	// hold the lock for the parent, and run no tests.
	if dir := os.Getenv(handledLockHolderEnv); dir != "" {
		os.Exit(holdHandledLockForParent(dir))
	}

	// The same for TestARoundNeverPutsAnOlderWaitersRecordBack: this process
	// is the poller.
	if dir := os.Getenv(recordPollerEnv); dir != "" {
		os.Exit(pollRecordForParent(dir))
	}

	// And for TestAStoppedListenerDoesNotTakeTheSessionFromTheNewest: this
	// process is one of its listeners.
	if dir := os.Getenv(waitProcessEnv); dir != "" {
		os.Exit(waitForParent(dir))
	}

	guard := closeTheMachine()
	profile.SkipThisCheckout()
	probeTheRealWay()
	presenceSpawn = func(Env, string, string) error { return nil }
	// No test starts this test binary as a daemon or a listener: it would
	// run every test again, and those start more. A test that starts a
	// script of its own as Self still starts it.
	self, _ := os.Executable()
	realDaemon, realListener := daemonSpawn, listenerSpawn
	daemonSpawn = func(env Env, in Input) error {
		if env.Self == self {
			return nil
		}

		return realDaemon(env, in)
	}
	listenerSpawn = func(env Env) error {
		if env.Self == self {
			return nil
		}

		return realListener(env)
	}
	// No test reads this machine's ~/.parley/scope: parley is on for every
	// test that does not ask otherwise (scope_test.go asks).
	ScopeAt = func(string, string) scope.Answer { return scope.Answer{On: true, Source: scope.SourceBuiltIn} }
	// No test asks GitHub for releases or starts the detached check; the
	// upgrade tests point ReleaseAPI at their own fake release server.
	ReleaseAPI = "http://127.0.0.1:1/repos/quantumwake/parley/releases/latest"
	UpgradeSpawn = func(Env) error { return nil }
	codexDir = func() string { return "" }
	// No test reads the real grant list: a session start would otherwise
	// sign in to statefs.ai. A test that needs one stubs its own.
	grantedChannels = func(context.Context, Env) ([]agentaccess.AgentChannel, error) {
		return nil, agentaccess.ErrNoChannels
	}
	// A wait that sees its binary replaced execs the new one in place
	// In a test that would replace the test process itself with
	// the stand-in script, which exits 0 and silently ends the run: 89 tests
	// never ran from then on. Tests exec nothing; one that checks the exec
	// stubs its own.
	waitExec = func(string, []string, []string) error {
		return errors.New("tests do not exec")
	}
	// A wait finds its agent process with ps. Tests run no agent: no host,
	// so the attached-twice check is off unless a test sets one.
	waitHost = func() *HostProc { return nil }
	// Tests run as a terminal, whatever host runs `go test`: the agent
	// session gate (actas.go) is on only where a test turns it on.
	agentHost = func() string { return "" }
	code := m.Run()
	if err := guard(); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		code = 1
	}

	os.Exit(code)
}

// statefsAIOn names a statefs.ai for this test, as STATEFS_AI_APP would on
// a machine that set it: statefs.ai has no default. The stubs below stand
// in for every call, so nothing is sent to it.
func statefsAIOn(t *testing.T) {
	t.Helper()
	t.Setenv("STATEFS_AI_APP", "https://ai.example.test")
}

// spyPresence records the states hooks spawn a ping for, and never spawns.
func spyPresence(t *testing.T) *[]string {
	t.Helper()
	statefsAIOn(t)
	var sent []string
	prev := presenceSpawn
	presenceSpawn = func(_ Env, state, _ string) error {
		sent = append(sent, state)
		return nil
	}
	t.Cleanup(func() { presenceSpawn = prev })
	return &sent
}

func TestEachHookReportsItsState(t *testing.T) {
	for _, c := range []struct {
		event   string
		blocked bool
		want    string
	}{
		{"SessionStart", false, "starting"},
		{"UserPromptSubmit", false, "thinking"},
		{"PreToolUse", false, "working"},
		{"PostToolUse", false, "working"},
		{"Stop", false, "listening"},
		{"Stop", true, "thinking"}, // a blocked Stop keeps the agent working
		{"SessionEnd", false, ""},
	} {
		if got := hookStateFor(c.event, c.blocked); got != c.want {
			t.Errorf("%s blocked=%v: %q, want %q", c.event, c.blocked, got, c.want)
		}
	}
}

func TestAHookSendsAChangeAtOnceAndARepeatOnlyAfterResend(t *testing.T) {
	_, b := gateEnv(t)
	sent := spyPresence(t)
	now := time.UnixMilli(1_700_000_000_000)

	hookPresence(b, "thinking", "", now)
	hookPresence(b, "working", "", now.Add(time.Second))            // a change goes out at once
	hookPresence(b, "working", "", now.Add(2*time.Second))          // a repeat inside hookResend does not
	hookPresence(b, "working", "", now.Add(time.Second+hookResend)) // past it, it is sent again
	if got := strings.Join(*sent, ","); got != "thinking,working,working" {
		t.Fatalf("sent %q", got)
	}
}

func TestAFailedPingBacksTheHooksOff(t *testing.T) {
	_, b := gateEnv(t)
	sent := spyPresence(t)
	prev := presenceSend
	presenceSend = func(context.Context, Env, string) error { return errors.New("statefs.ai down") }
	t.Cleanup(func() { presenceSend = prev })

	if err := PresencePing(context.Background(), b, "working"); err == nil {
		t.Fatal("the ping reports its failure")
	}
	hookPresence(b, "thinking", "", time.Now())
	if len(*sent) != 0 {
		t.Fatalf("hooks send nothing while backing off: %v", *sent)
	}
	if st := readPresence(b).State; st != "thinking" {
		t.Fatalf("but the state is still recorded for wait: %q", st)
	}
}

func TestAWaitCarriesAFreshBusyStateAndThenListens(t *testing.T) {
	_, b := gateEnv(t)
	spyPresence(t)
	now := time.UnixMilli(1_700_000_000_000)
	if got := waitPresenceState(b, now); got != "listening" {
		t.Fatalf("no hook yet: %q", got)
	}
	hookPresence(b, "working", "", now)
	if got := waitPresenceState(b, now.Add(30*time.Second)); got != "working" {
		t.Fatalf("a fresh busy state is carried, not overwritten with listening: %q", got)
	}
	if got := waitPresenceState(b, now.Add(hookStateFresh+time.Second)); got != "listening" {
		t.Fatalf("a stale one is not: %q", got)
	}
	hookPresence(b, "listening", "", now.Add(time.Minute))
	if got := waitPresenceState(b, now.Add(time.Minute+time.Second)); got != "listening" {
		t.Fatalf("Stop's listening is listening: %q", got)
	}
}

// The hook must not wait on the network: a ping that never returns does not
// delay it, because the ping runs in a detached process, not in the hook.
func TestTheStopHookDoesNotWaitOnPresence(t *testing.T) {
	_, b := gateEnv(t)
	sent := spyPresence(t)
	prev := presenceSend
	presenceSend = func(ctx context.Context, _ Env, _ string) error { <-ctx.Done(); return ctx.Err() } // a service that never answers
	t.Cleanup(func() { presenceSend = prev })

	start := time.Now()
	var out bytes.Buffer
	in := strings.NewReader(`{"hook_event_name":"Stop","session_id":"` + b.Session + `"}`)
	if err := Handle(context.Background(), b, in, &out); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("the Stop hook took %s", d)
	}
	if strings.Join(*sent, ",") != "listening" {
		t.Fatalf("Stop reports listening: %v", *sent)
	}
}

// Cursor's preToolUse, as hooks.log recorded it, is working. stop is
// listening. The session is conversation_id, not a Claude session_id.
func TestCursorHooksDrivePresence(t *testing.T) {
	_, b := gateEnv(t)
	b.Session = ""
	sent := spyPresence(t)

	var out bytes.Buffer
	pre := strings.NewReader(`{"hook_event_name":"preToolUse","conversation_id":"cursor-1","tool_name":"Read","tool_input":{},"tool_use_id":"call-1","cwd":"/repo"}`)
	if err := Handle(context.Background(), b, pre, &out); err != nil {
		t.Fatal(err)
	}
	b.Session = "cursor-1"
	if st := readPresence(b).State; st != "working" {
		t.Fatalf("preToolUse records %q", st)
	}

	out.Reset()
	stop := strings.NewReader(`{"hook_event_name":"stop","conversation_id":"cursor-1"}`)
	if err := Handle(context.Background(), b, stop, &out); err != nil {
		t.Fatal(err)
	}
	if st := readPresence(b).State; st != "listening" {
		t.Fatalf("stop records %q", st)
	}
	if got := strings.Join(*sent, ","); got != "working,listening" {
		t.Fatalf("sent %q", got)
	}
}

// One mutation of that payload: no id on stdin, so the hook takes
// CURSOR_CONVERSATION_ID. A Claude payload that already has session_id
// does not.
func TestCursorHookTakesTheEnvSessionWhenThePayloadHasNone(t *testing.T) {
	_, b := gateEnv(t)
	b.Session = ""
	sent := spyPresence(t)
	t.Setenv("CURSOR_CONVERSATION_ID", "cursor-env")

	var out bytes.Buffer
	in := strings.NewReader(`{"hook_event_name":"preToolUse","tool_name":"Shell","tool_input":{},"tool_use_id":"call-2","cwd":"/repo"}`)
	if err := Handle(context.Background(), b, in, &out); err != nil {
		t.Fatal(err)
	}
	b.Session = "cursor-env"
	if st := readPresence(b).State; st != "working" {
		t.Fatalf("env session records %q", st)
	}
	if len(*sent) != 1 || (*sent)[0] != "working" {
		t.Fatalf("sent %v", *sent)
	}

	out.Reset()
	claude := strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"claude-1","tool_name":"Bash","tool_input":{}}`)
	if err := Handle(context.Background(), b, claude, &out); err != nil {
		t.Fatal(err)
	}
	b.Session = "claude-1"
	if st := readPresence(b).State; st != "working" {
		t.Fatalf("claude session records %q", st)
	}
	b.Session = "cursor-env"
	if st := readPresence(b).State; st != "working" {
		t.Fatalf("the cursor session was overwritten: %q", st)
	}
}

// No session, no presence: a plain terminal's hook reports nothing.
func TestNoSessionNoPresence(t *testing.T) {
	_, b := gateEnv(t)
	sent := spyPresence(t)
	b.Session = ""
	hookPresence(b, "working", "", time.Now())
	if len(*sent) != 0 {
		t.Fatalf("sent %v", *sent)
	}
}

// A hook is a short lived process; the session that spawned it is its
// parent. Recording that parent is what later lets a reader tell an open
// seat from one whose terminal was closed, so the hook must write it.
func TestAHookRecordsTheSessionItBelongsTo(t *testing.T) {
	_, b := gateEnv(t)
	spyPresence(t)

	prev := hookOwnerPID
	hookOwnerPID = func() int { return 4242 }
	t.Cleanup(func() { hookOwnerPID = prev })

	hookPresence(b, "working", "", time.Now())

	if got := readPresence(b).OwnerPID; got != 4242 {
		t.Fatalf("presence records owner pid %d, want the session's 4242", got)
	}
}

// The detached ping and the backoff writer are not children of the
// session, so neither may stamp its own parent over the owner. Both read
// the file before writing it; this pins that they keep the field.
func TestTheBackoffWriterKeepsTheRecordedOwner(t *testing.T) {
	_, b := gateEnv(t)
	spyPresence(t)

	prev := hookOwnerPID
	hookOwnerPID = func() int { return 4242 }
	t.Cleanup(func() { hookOwnerPID = prev })

	prevSend := presenceSend
	presenceSend = func(context.Context, Env, string) error { return errors.New("statefs.ai down") }
	t.Cleanup(func() { presenceSend = prevSend })

	hookPresence(b, "working", "", time.Now())
	_ = PresencePing(context.Background(), b, "working")

	if readPresence(b).DownUntilMs == 0 {
		t.Fatal("the failed ping did not write a backoff, so this proves nothing")
	}

	if got := readPresence(b).OwnerPID; got != 4242 {
		t.Fatalf("the owner pid became %d after a backoff write, want 4242", got)
	}
}
