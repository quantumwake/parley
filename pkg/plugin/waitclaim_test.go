package plugin

import (
	"context"
	"fmt"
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
	env, holder, got := claimAgainst(t, "newer")
	for range 3 {
		clearClaim(env, "newer") // the older wait took its lock back (yield)
		waitUntil(t, func() bool { return readClaim(env) == "newer" }, "the claim is made again")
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
