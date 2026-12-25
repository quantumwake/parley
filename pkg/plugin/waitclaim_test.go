package plugin

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
)

// slowScan answers one conversation late.
type slowScan struct {
	store.Store
	id    string
	delay time.Duration
}

func (s slowScan) Scan(ctx context.Context, ns string, from, to store.Position) iter.Seq2[event.Event, error] {
	if ns == s.id {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
		}
	}

	return s.Store.Scan(ctx, ns, from, to)
}

// claimAgainst starts a claim on a session whose lock the test holds, as an
// older wait does, and returns once the claim is written.
func claimAgainst(t *testing.T, token string) (env Env, holder *os.File, got chan error) {
	t.Helper()
	env = recordEnv(t.TempDir())
	if err := os.MkdirAll(waitDir(env), 0o700); err != nil {
		t.Fatal(err)
	}

	holder, err := tryLock(filepath.Join(waitDir(env), "wait.lock"))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	got = make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		lock, err := claimWait(ctx, env, token)
		if err == nil {
			lock.release()
		}
		got <- err
	}()
	t.Cleanup(func() { cancel(); <-done; _ = holder.Close() })
	waitUntil(t, func() bool { return readClaim(env) == token }, "the claim is written")
	return env, holder, got
}

// The older wait gives its lock up for a short time. A new wait that misses
// it finds its claim cleared, claims again, and has the session the next time.
func TestAClaimThatWasClearedIsMadeAgain(t *testing.T) {
	env, holder, got := claimAgainst(t, "7-2000000000")
	for range 3 {
		clearClaim(env, "7-2000000000") // the older wait took its lock back (yield)
		waitUntil(t, func() bool { return readClaim(env) == "7-2000000000" }, "the claim is made again")
	}

	_ = holder.Close()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the new wait did not take the session")
	}

	if c := readClaim(env); c != "" {
		t.Errorf("a claim is left behind: %q", c)
	}
}

// A wait whose claim a newer one replaced does not claim again: it would
// take the session back from the newer one.
func TestAClaimThatANewerOneReplacedIsNotMadeAgain(t *testing.T) {
	env, _, _ := claimAgainst(t, "first")
	if err := os.WriteFile(claimFile(env), []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}

	time.Sleep(350 * time.Millisecond) // it looks every 100 ms
	clearClaim(env, "second")          // the second has the session now
	for end := time.Now().Add(500 * time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if c := readClaim(env); c != "" {
			t.Fatalf("the replaced wait claimed again: %q", c)
		}
	}
}

// A claim that is there is never written over.
func TestClaimAgainKeepsAnotherClaim(t *testing.T) {
	env := recordEnv(t.TempDir())
	if err := os.MkdirAll(waitDir(env), 0o700); err != nil {
		t.Fatal(err)
	}

	claimAgain(env, "second")
	claimAgain(env, "first")
	if c := readClaim(env); c != "second" {
		t.Errorf("the claim is %q", c)
	}
}

// The session's record tells a wait that was stopped that a newer one took
// the session meanwhile. An older one that had it late is not newer.
func TestWhichHolderIsNewer(t *testing.T) {
	env := recordEnv(t.TempDir())
	const token = "rewake-7-2000000000" // began at 2,000 ms
	if heldByNewer(env, token) {
		t.Error("no record is newer")
	}

	for _, c := range []struct {
		name  string
		state WaitState
		newer bool
	}{
		{"newer", WaitState{StartedMs: 2500, SinceNs: 2000000001}, true},
		{"the same time", WaitState{StartedMs: 2500, SinceNs: 2000000000}, false},
		{"older, had the session late", WaitState{StartedMs: 9000, SinceNs: 1999999999}, false},
		{"0.13.0, later", WaitState{StartedMs: 2001}, true},
		{"0.13.0, earlier", WaitState{StartedMs: 1999}, false},
	} {
		c.state.PID = os.Getpid()
		if err := recordWaiter(env, c.state); err != nil {
			t.Fatal(err)
		}

		if got := heldByNewer(env, token); got != c.newer {
			t.Errorf("%s: %v", c.name, got)
		}
	}

	if heldByNewer(env, "a token") {
		t.Error("a token with no time is older than none")
	}
}

// A wait that was stopped saw no newer claim, and does not claim from the
// newer one that has the session now.
func TestAWaitThatWasStoppedDoesNotClaimFromANewerOne(t *testing.T) {
	env, _, _ := claimAgainst(t, "7-2000000000")
	if err := recordWaiter(env, WaitState{PID: os.Getpid(), SinceNs: 2000000001}); err != nil {
		t.Fatal(err)
	}

	clearClaim(env, "7-2000000000")
	for end := time.Now().Add(500 * time.Millisecond); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if c := readClaim(env); c != "" {
			t.Fatalf("it claimed again: %q", c)
		}
	}
}

// A wait that has the session gives way to a newer one only.
func TestWhichClaimAWaitAnswers(t *testing.T) {
	env := recordEnv(t.TempDir())
	if err := os.MkdirAll(waitDir(env), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name, token, claim string
		answered, left     bool
	}{
		{"newer", "7-2000", "8-3000", true, true},
		{"newer, a hook", "7-2000", "rewake-8-3000", true, true},
		{"older", "7-2000", "8-1000", false, false},
		{"older, a hook", "7-2000", "rewake-8-1000", false, false},
		{"older than a hook", "rewake-7-2000", "8-1000", false, false},
		{"the same time", "7-2000", "8-2000", true, true},
		{"a longer number is newer", "7-999", "8-1000", true, true},
		{"its own", "7-2000", "7-2000", false, true},
		{"cannot be read", "7-2000", "claim", true, true},
		{"no time", "7-2000", "8-", true, true},
		{"a time of zero", "7-2000", "8-0", true, true},
	} {
		if err := os.WriteFile(claimFile(env), []byte(c.claim), 0o600); err != nil {
			t.Fatal(err)
		}

		if got := claimToAnswer(env, c.token); (got == c.claim) != c.answered || (got != "" && got != c.claim) {
			t.Errorf("%s: answered %q", c.name, got)
		}

		if left := readClaim(env) != ""; left != c.left {
			t.Errorf("%s: the claim is there: %v", c.name, left)
		}
	}
}

// A wait clears the claim of an older one and keeps its lock all the time: a
// claim that is there when it starts, and one that comes while it is idle.
func TestAWaitKeepsItsLockWhenAnOlderOneClaims(t *testing.T) {
	clearHosts(t)
	a := followIssues(t)
	withBellStore(t, a, time.Minute) // one round, then idle
	if err := os.MkdirAll(waitDir(a), 0o700); err != nil {
		t.Fatal(err)
	}

	claim := func() {
		if err := os.WriteFile(claimFile(a), []byte("8-1000"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	claim()
	var out bytes.Buffer
	done := goWait(t, a, time.Hour, &out)
	waitUntil(t, func() bool { return waitRecorded(a) }, "the wait has the session")
	for _, when := range []string{"at its start", "while it is idle"} {
		for end := time.Now().Add(30 * time.Second); readClaim(a) != ""; time.Sleep(5 * time.Millisecond) {
			select {
			case err := <-done:
				t.Fatalf("%s: the wait ended: %v", when, err)
			default:
			}

			if !waitHeld(waitDir(a)) {
				t.Fatalf("%s: it let its lock go for an older claim", when)
			}

			if time.Now().After(end) {
				t.Fatalf("%s: the claim is left", when)
			}
		}

		time.Sleep(300 * time.Millisecond) // the first round is over
		if when == "at its start" {
			claim()
		}
	}
}

func waitRecorded(env Env) bool {
	w, ok := readWaitState(waitFile(env))
	return ok && w.SinceNs != 0
}

// A wait that goes on in a new binary is the same wait: a listener that
// claimed the session meanwhile is newer than it.
func TestAReexecKeepsWhenTheWaitBegan(t *testing.T) {
	now, began := time.Unix(0, 5000), time.Unix(0, 3000)
	var env []string
	prev := waitExec
	waitExec = func(_ string, _, e []string) error { env = e; return nil }
	t.Cleanup(func() { waitExec = prev })
	t.Setenv(waitSinceEnv, "1")
	if err := reexecWait("parley", time.Time{}, began); err != nil {
		t.Fatal(err)
	}

	var carried []string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, waitSinceEnv+"="); ok {
			carried = append(carried, v)
		}
	}

	if len(carried) != 1 {
		t.Fatalf("carried %q", carried)
	}

	for v, want := range map[string]time.Time{carried[0]: began, "": now, "soon": now, "-4": now, "9000": now} {
		t.Setenv(waitSinceEnv, v)
		if got := inheritedSince(now); !got.Equal(want) {
			t.Errorf("%q: began at %d, want %d", v, got.UnixNano(), want.UnixNano())
		}

		if _, left := os.LookupEnv(waitSinceEnv); left {
			t.Errorf("%q is left for a child", v)
		}
	}
}

// What a wait says when it ends. "Every followed conversation" is said only
// when each one answered, and with a refusal.
func TestAWaitSaysEveryOneWasRefusedOnlyWhenItWas(t *testing.T) {
	env := recordEnv(t.TempDir())
	refused := fmt.Errorf("%w: HTTP 403 no grant", store.ErrRefused)
	other := fmt.Errorf("HTTP 500")
	const every, one, lost = "every followed conversation was refused", "cannot read a: ", "lost the directory"
	for _, c := range []struct {
		name      string
		failed    map[string]error
		report    []string
		allFailed bool
		slow      int
		want      string
	}{
		{"each refused", map[string]error{"a": refused, "b": refused}, []string{"a", "b"}, true, 0, every},
		{"each refused, one reported before", map[string]error{"a": refused, "b": refused}, []string{"a"}, true, 0, every},
		{"one refused, one slow", map[string]error{"a": refused}, []string{"a"}, true, 1, one},
		{"one refused, one with another error", map[string]error{"a": refused, "b": other}, []string{"a"}, true, 0, one},
		{"one refused, one read", map[string]error{"a": refused}, []string{"a"}, false, 0, one},
		{"none can be reached", map[string]error{"a": other, "b": other}, []string{"a", "b"}, true, 0, lost},
		{"none can be reached, one slow", map[string]error{"a": other}, []string{"a"}, true, 1, lost},
	} {
		if got := waitFailure(env, c.failed, c.report, c.allFailed, c.slow).Error(); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The same through a wait: the healthy conversation is slow in the round
// that finds the refused one.
func TestASlowConversationIsNotCountedAsRefused(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111")
	a := s["aaaaaaaa-1111"]
	follow(t, a, "issues", "other")
	fs := withWaitStore(t, a)
	fs.set(mustID(t, a, "other"), fmt.Errorf("%w: HTTP 403 no grant", store.ErrRefused), 0)
	slow := slowScan{Store: fs, id: mustID(t, a, "issues"), delay: 700 * time.Millisecond}
	waitStore = func(Env) (store.Store, error) { return slow, nil }

	err := Wait(context.Background(), a, nil, time.Minute, &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "cannot read other") {
		t.Fatalf("the refused one is reported on its own: %v", err)
	}
}

// waitProcessEnv makes this test binary a `parley wait` of its own process.
const waitProcessEnv = "PARLEY_TEST_WAIT_PROCESS"

func waitForParent(dir string) int {
	env := Env{DataDir: dir, IdentityPath: filepath.Join(dir, "identity"), Session: "aaaaaaaa-1111"}
	if err := Wait(context.Background(), env, nil, time.Minute, io.Discard); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	return 0
}
