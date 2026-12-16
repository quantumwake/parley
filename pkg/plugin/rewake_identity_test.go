package plugin

import (
	"bytes"
	"context"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
)

// identityStore is one identity's view of a shared store: it records which
// conversations it was asked to read, and refuses the ones that identity
// has no grant on, the way the directory answers 403.
type identityStore struct {
	store.Store
	who    string
	refuse map[string]bool

	mu    sync.Mutex
	reads map[string]int
}

func (s *identityStore) Scan(ctx context.Context, ns string, from, to store.Position) iter.Seq2[event.Event, error] {
	s.mu.Lock()
	s.reads[ns]++
	s.mu.Unlock()
	if s.refuse[ns] {
		return func(yield func(event.Event, error) bool) {
			yield(event.Event{}, fmt.Errorf("%w: HTTP 403 (%s has no grant on %s)", store.ErrRefused, s.who, ns))
		}
	}

	return s.Store.Scan(ctx, ns, from, to)
}

func (s *identityStore) read(ns string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads[ns]
}

// Two sessions on one machine act as two identities: a as the machine's
// identity "agent" (x), b pinned to "yuser" (y). One listener, under the one
// poller lock of the data directory, serves both. Each session is read with
// its own identity's credentials, and addressed as that identity:
//
//   - ychan, which only y can read, wakes b with its post; it is read only
//     with y's credentials, never with x's (which the directory refuses);
//   - a question to @yuser wakes b, not a;
//   - y's own post wakes a, not b (b wrote it).
func TestEachSessionIsReadAndAddressedAsItsOwnIdentity(t *testing.T) {
	a, machine, person := rewakeSetup(t)
	ydir := t.TempDir()
	yid, _ := identityfile.Generate("yuser")
	if err := identityfile.Write(filepath.Join(ydir, "identity"), yid); err != nil {
		t.Fatal(err)
	}

	b := a
	b.Session = "bbbbbbbb-2222"
	b.IdentityPath = filepath.Join(ydir, "identity")

	var out bytes.Buffer
	ctx := context.Background()
	for _, ch := range []string{"xchan", "ychan", "both"} {
		if err := CreateShared(ctx, person, ch, "", nil, &out); err != nil {
			t.Fatal(err)
		}
	}

	for _, j := range []struct {
		env Env
		ch  string
	}{{a, "xchan"}, {a, "both"}, {b, "ychan"}, {b, "both"}, {person, "xchan"}, {person, "ychan"}, {person, "both"}} {
		if err := Join(ctx, j.env, j.ch, "full", "all", "", &out); err != nil {
			t.Fatal(err)
		}
	}

	shared, err := StoreFromEnv(a)
	if err != nil {
		t.Fatal(err)
	}

	ychan := subID(t, b, "ychan")
	x := &identityStore{Store: shared, who: "agent", refuse: map[string]bool{ychan: true}, reads: map[string]int{}}
	y := &identityStore{Store: shared, who: "yuser", refuse: map[string]bool{}, reads: map[string]int{}}
	waitStore = func(e Env) (store.Store, error) {
		if e.IdentityPath == b.IdentityPath {
			return y, nil
		}
		return x, nil
	}

	for _, s := range []Env{a, b} {
		if err := Arm(s); err != nil {
			t.Fatal(err)
		}
	}

	goListen(t, machine)
	ha, hb := goRewake(t, a, "Stop"), goRewake(t, b, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) && hookWaiting(b) }, "both hooks wait")
	waitUntil(t, func() bool { return waitHeld(identityWaitDir(a)) }, "one poller lock for the data directory, held by the listener")

	if err := Post(ctx, person, "ychan", "question", "only y can read this", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if c := hb.exit(t, 5*time.Second); c != 2 || !strings.Contains(hb.stderr.String(), "only y can read this") {
		t.Fatalf("b is woken with ychan's post, read as y: %d %q", c, hb.stderr.String())
	}

	if x.read(ychan) != 0 || y.read(ychan) == 0 {
		t.Fatalf("ychan is read with y's credentials only: x %d, y %d", x.read(ychan), y.read(ychan))
	}

	hb = goRewake(t, b, "Stop")
	waitUntil(t, func() bool { return hookWaiting(b) }, "b's next hook waits")
	if err := Post(ctx, person, "both", "question", "a question for yuser", "yuser", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if c := hb.exit(t, 5*time.Second); c != 2 || !strings.Contains(hb.stderr.String(), "a question for yuser") {
		t.Fatalf("the question to @yuser wakes b: %d %q", c, hb.stderr.String())
	}

	time.Sleep(10 * WaitPoll)
	if !ha.running() {
		t.Fatalf("a question to @yuser must not wake a (agent): %q", ha.stderr.String())
	}

	hb = goRewake(t, b, "Stop")
	waitUntil(t, func() bool { return hookWaiting(b) }, "b's next hook waits")
	if err := Post(ctx, b, "both", "question", "y asks everyone", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if c := ha.exit(t, 5*time.Second); c != 2 || !strings.Contains(ha.stderr.String(), "y asks everyone") {
		t.Fatalf("y's post wakes a: %d %q", c, ha.stderr.String())
	}

	if strings.Contains(ha.stderr.String(), "a question for yuser") || strings.Contains(ha.stderr.String(), "only y can read this") {
		t.Fatalf("a was handed posts that were b's: %q", ha.stderr.String())
	}

	time.Sleep(10 * WaitPoll)
	if !hb.running() {
		t.Fatalf("b's own post must not wake b: %q", hb.stderr.String())
	}
}

// subID is the conversation id env follows as name.
func subID(t *testing.T, env Env, name string) string {
	t.Helper()
	for _, s := range Subscriptions(env) {
		if s.Name == name {
			return s.ID
		}
	}

	t.Fatalf("%s does not follow %s", env.Session, name)
	return ""
}

// A `parley wait` records the identity it acts as too, so a poller that is
// another identity's (here the listener) reads for it as that identity.
func TestABackgroundWaitIsReadAsItsOwnIdentity(t *testing.T) {
	a, machine, person := rewakeSetup(t)
	ydir := t.TempDir()
	yid, _ := identityfile.Generate("yuser")
	if err := identityfile.Write(filepath.Join(ydir, "identity"), yid); err != nil {
		t.Fatal(err)
	}

	b := a
	b.Session = "bbbbbbbb-2222"
	b.IdentityPath = filepath.Join(ydir, "identity")
	var out bytes.Buffer
	ctx := context.Background()
	if err := CreateShared(ctx, person, "ychan", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	for _, e := range []Env{b, person} {
		if err := Join(ctx, e, "ychan", "full", "all", "", &out); err != nil {
			t.Fatal(err)
		}
	}

	shared, err := StoreFromEnv(a)
	if err != nil {
		t.Fatal(err)
	}

	ychan := subID(t, b, "ychan")
	x := &identityStore{Store: shared, who: "agent", refuse: map[string]bool{ychan: true}, reads: map[string]int{}}
	y := &identityStore{Store: shared, who: "yuser", refuse: map[string]bool{}, reads: map[string]int{}}
	waitStore = func(e Env) (store.Store, error) {
		if e.IdentityPath == b.IdentityPath {
			return y, nil
		}
		return x, nil
	}

	// a's hook gives the listener a waiter, so it holds the poller lock
	// before b's wait starts: b's wait is a waiter the listener serves.
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	goListen(t, machine)
	goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) && waitHeld(identityWaitDir(a)) }, "the listener holds the poller lock")
	var got lockedBuffer
	done := goWait(t, b, time.Minute, &got)
	waitUntil(t, func() bool {
		w, ok := readWaitState(waitFile(b))
		return ok && w.Identity != nil && w.Identity.Path == b.IdentityPath
	}, "the wait records its identity")
	if err := Post(ctx, person, "ychan", "question", "for y's wait", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if err != nil || !strings.Contains(got.String(), "for y's wait") {
			t.Fatalf("the wait is served as y: %v %q", err, got.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait was not served")
	}

	if x.read(ychan) != 0 {
		t.Fatal("ychan was read with the listener's identity")
	}
}

// A wait takes its lock before it records who it acts as. While that record
// is missing, or is an ended wait's, the listener leaves the wait out: it
// must not read the conversations as itself. The lock is held here for a
// second and a half, so this fails each time without the rule.
func TestAWaitWithNoIdentityYetIsLeftOut(t *testing.T) {
	for _, ended := range []bool{false, true} {
		t.Run(fmt.Sprintf("an ended wait's record %v", ended), func(t *testing.T) {
			a, machine, person := rewakeSetup(t)
			ydir := t.TempDir()
			yid, _ := identityfile.Generate("yuser")
			if err := identityfile.Write(filepath.Join(ydir, "identity"), yid); err != nil {
				t.Fatal(err)
			}

			b := a
			b.Session = "bbbbbbbb-2222"
			b.IdentityPath = filepath.Join(ydir, "identity")
			var out bytes.Buffer
			ctx := context.Background()
			if err := CreateShared(ctx, person, "ychan", "", nil, &out); err != nil {
				t.Fatal(err)
			}

			for _, e := range []Env{b, person} {
				if err := Join(ctx, e, "ychan", "full", "all", "", &out); err != nil {
					t.Fatal(err)
				}
			}

			shared, err := StoreFromEnv(a)
			if err != nil {
				t.Fatal(err)
			}

			ychan := subID(t, b, "ychan")
			x := &identityStore{Store: shared, who: "agent", refuse: map[string]bool{ychan: true}, reads: map[string]int{}}
			y := &identityStore{Store: shared, who: "yuser", refuse: map[string]bool{}, reads: map[string]int{}}
			waitStore = func(e Env) (store.Store, error) {
				if e.IdentityPath == b.IdentityPath {
					return y, nil
				}

				return x, nil
			}

			if ended {
				if err := writeJSONFile(waitFile(b), WaitState{PID: deadPID(t), StartedMs: 1, Identity: waiterIdentityOf(a)}); err != nil {
					t.Fatal(err)
				}
			}

			if err := os.MkdirAll(waitDir(b), 0o700); err != nil {
				t.Fatal(err)
			}

			lock, err := tryLock(filepath.Join(waitDir(b), "wait.lock"))
			if err != nil {
				t.Fatal(err)
			}

			if err := Arm(a); err != nil {
				t.Fatal(err)
			}

			goListen(t, machine)
			goRewake(t, a, "Stop")
			waitUntil(t, func() bool { return hookWaiting(a) && waitHeld(identityWaitDir(a)) }, "the listener holds the poller lock")
			if err := Post(ctx, person, "ychan", "question", "for y's wait", "", "", nil, &out); err != nil {
				t.Fatal(err)
			}

			time.Sleep(1500 * time.Millisecond)
			if n := x.read(ychan); n != 0 {
				t.Fatalf("the listener read ychan %d times as itself", n)
			}

			if why, err := os.ReadFile(failFile(b)); err == nil {
				t.Fatalf("the wait was told that it failed: %s", why)
			}

			// The wait records its identity: the next round serves it.
			lock.Close()
			var got lockedBuffer
			select {
			case err := <-goWait(t, b, time.Minute, &got):
				if err != nil || !strings.Contains(got.String(), "for y's wait") {
					t.Fatalf("the wait is served as y: %v %q", err, got.String())
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the wait was not served")
			}

			if x.read(ychan) != 0 {
				t.Fatal("ychan was read with the listener's identity")
			}
		})
	}
}
