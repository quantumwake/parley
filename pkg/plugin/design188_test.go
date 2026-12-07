package plugin

import (
	"bytes"
	"context"
	"iter"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
)

// Whole-design review of handled-once delivery: each test states an invariant and fails
// where the design breaks it.

// I1. A hook's round (pendingRound -> takePending) claims the posts and
// moves the session's cursor under the handled lock, and keeps no copy: the
// posts live only in the hook process's memory until it writes its output.
// A hook the host kills (its timeout) or whose output is discarded after
// that point has lost them for the whole machine: the session's cursor
// passed them, and its claim keeps the terminal off them for good.
func TestDesignAHookKilledAfterItsCursorMovedLosesThePost(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	seen(t, sess)
	if err := Post(ctx, person, "issues", "comment", "hook-died-holding-this", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	st, err := StoreFromEnv(sess)
	if err != nil {
		t.Fatal(err)
	}

	// The hook's round, as injectLines runs it. The process is killed right
	// after it returns: nothing is written to the host.
	items, ran, _ := pendingRound(ctx, sess, st, Subscriptions(sess))
	if !ran || len(items) != 1 {
		t.Fatalf("the hook's round took %d posts (ran %v), want 1", len(items), ran)
	}

	var all strings.Builder
	all.WriteString(Inject(ctx, sess)) // the session's next turn
	var w bytes.Buffer
	_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
	all.WriteString(w.String())
	_ = os.Remove(presencePath(sess)) // and the session never comes back
	for i := 0; i < 2; i++ {
		w.Reset()
		_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
		all.WriteString(w.String())
	}

	if !strings.Contains(all.String(), "hook-died-holding-this") {
		t.Fatalf("LOST: the post was shown to nobody on this machine (session's next turn and three terminal waits): %q", all.String())
	}
}

// I1. A session that claimed a post and died before its cursor moved is
// honoured while it still counts as live (a hook ran within SeatLiveFor).
// The terminal's cursor passes the post in that window and nothing records
// it for a second look, so once the session stops counting as live the
// terminal never takes it.
func TestDesignAClaimHonouredByLivenessIsNeverLookedAtAgain(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	if err := Post(ctx, person, "issues", "comment", "claimed-then-died", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	seen(t, sess) // a hook ran moments ago: the session counts as live
	sub := Subscriptions(sess)[0]
	if err := claimHandled(sess, []pendingPost{{sub: sub, pos: 1}}); err != nil {
		t.Fatal(err)
	}
	// Killed here, before the copy and the cursor.

	var all strings.Builder
	var w bytes.Buffer
	_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
	all.WriteString(w.String())
	if got := terminalCursor(t, term, "issues"); got < 1 {
		t.Skipf("the terminal's cursor did not pass the claimed post (%d): no window", got)
	}

	_ = os.Remove(presencePath(sess)) // SeatLiveFor ran out; the session never came back
	for i := 0; i < 3; i++ {
		w.Reset()
		_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
		all.WriteString(w.String())
	}

	if !strings.Contains(all.String(), "claimed-then-died") {
		t.Fatalf("LOST: the terminal passed a post a live session had only claimed, and never took it once that session was gone: %q", all.String())
	}
}

// gatedStore holds every Scan until the gate is opened.
type gatedStore struct {
	store.Store
	gate chan struct{}
}

func (g *gatedStore) Scan(ctx context.Context, ns string, from, to store.Position) iter.Seq2[event.Event, error] {
	<-g.gate
	return g.Store.Scan(ctx, ns, from, to)
}

// I1. The scanner keeps a read that outlived its round and hands its rows
// to the round that finds it done. That read began at the furthest-behind
// cursor of the waiters of ITS round. A waiter that arrives while it runs,
// further behind (here the terminal, behind a digest session's drops), is
// handed rows that start past its cursor, and fanoutFor moves it to their
// head: the rows in between are never read for it.
func TestDesignAWaiterArrivingDuringASlowReadSkipsItsBacklog(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	if err := Join(ctx, sess, "issues", "digest", "all", "", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	for _, text := range []string{"backlog-one", "backlog-two", "backlog-three"} {
		if err := Post(ctx, person, "issues", "comment", text, "", "", nil, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}

	// The digest session passes the chatter; it is still the terminal's.
	_ = Inject(ctx, sess)
	if got := terminalCursor(t, term, "issues"); got != 0 {
		t.Fatalf("setup: the terminal's cursor is %d, want 0", got)
	}

	inner, _ := waitStore(term)
	gate := make(chan struct{})
	prev := waitStore
	waitStore = func(Env) (store.Store, error) { return &gatedStore{Store: inner, gate: gate}, nil }
	t.Cleanup(func() { waitStore = prev })

	// The session's wait is the poller; its read (from the session's
	// cursor, 3) hangs on a slow member.
	sdone := make(chan error, 1)
	go func() { sdone <- Wait(ctx, sess, nil, 4*time.Second, &bytes.Buffer{}) }()
	time.Sleep(400 * time.Millisecond)

	// The terminal's wait arrives meanwhile, at cursor 0.
	var mu sync.Mutex
	var tout bytes.Buffer
	tdone := make(chan error, 1)
	go func() { tdone <- Wait(ctx, term, nil, 3*time.Second, &lockedWriter{mu: &mu, w: &tout}) }()
	time.Sleep(400 * time.Millisecond)
	if err := Post(ctx, person, "issues", "comment", "after-the-slow-read", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	close(gate) // the member answers
	<-tdone
	<-sdone

	var all strings.Builder
	mu.Lock()
	all.WriteString(tout.String())
	mu.Unlock()
	for i := 0; i < 2; i++ {
		var w bytes.Buffer
		_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
		all.WriteString(w.String())
	}

	for _, text := range []string{"backlog-one", "backlog-two", "backlog-three", "after-the-slow-read"} {
		if !strings.Contains(all.String(), text) {
			t.Fatalf("LOST: the terminal never printed %q (its cursor is now %d): %q", text, terminalCursor(t, term, "issues"), all.String())
		}
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// I2. A post left to the session it is addressed to, then handled by ANOTHER
// session here, then abandoned by its addressee: the other session's claim
// was pruned (it lies at or below the terminal's cursor), so the terminal's
// second look takes the post too. Had the other session read it before the
// terminal's first look, its claim would have kept the terminal off it.
func TestDesignALeftPostAnotherSessionHandledIsAlsoPrinted(t *testing.T) {
	ctx := context.Background()
	s, person := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	x, other := s["aaaaaaaa-1111"], s["bbbbbbbb-2222"]
	term := x
	term.Session = ""
	var out bytes.Buffer
	_ = CreateShared(ctx, term, "issues", "", nil, &out)
	for _, e := range []Env{term, person, x, other} {
		if err := Join(ctx, e, "issues", "full", "all", "", &out); err != nil {
			t.Fatal(err)
		}
	}

	withWaitStore(t, term)
	if _, err := SetParticipant(x, "triager"); err != nil {
		t.Fatal(err)
	}

	seen(t, x)
	seen(t, other)
	if err := Post(ctx, person, "issues", "comment", "left-then-handled-elsewhere", "triager", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	var all strings.Builder
	var w bytes.Buffer
	_ = Wait(ctx, term, nil, 300*time.Millisecond, &w) // leaves it to x, cursor passes it
	all.WriteString(w.String())

	got := Inject(ctx, other) // sessions each see every post: the other session handles it
	if !strings.Contains(got, "left-then-handled-elsewhere") {
		t.Fatalf("setup: the other session was not handed the post: %q", got)
	}

	_ = os.Remove(presencePath(x)) // its addressee goes without reading it
	for i := 0; i < 2; i++ {
		w.Reset()
		_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
		all.WriteString(w.String())
	}

	if strings.Contains(all.String(), "left-then-handled-elsewhere") {
		t.Fatalf("HANDLED TWICE: a session here was handed the post and the terminal printed it too: %q", all.String())
	}
}
