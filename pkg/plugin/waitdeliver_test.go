package plugin

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// closedPipe is stdout after the shell that owned it has gone: every write
// fails. The posts must not be counted as delivered.
type closedPipe struct{}

func (closedPipe) Write([]byte) (int, error) { return 0, errors.New("write: broken pipe") }

func TestDevNullIsNotSomewhereToDeliver(t *testing.T) {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()

	// Whoever the parent is, session or terminal: a sink is a sink.
	for _, ppid := range []int{1, 4242} {
		for _, session := range []string{"", "aaaaaaaa-1111"} {
			if err := canDeliverTo(null, ppid, session); !errors.Is(err, ErrWaitDiscarded) {
				t.Fatalf("ppid %d session %q: canDeliverTo(/dev/null) = %v, want ErrWaitDiscarded", ppid, session, err)
			}
		}
	}
}

func TestAnOrphanedSessionWaitRetiresWhateverItsOutputIs(t *testing.T) {
	r, wpipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer wpipe.Close()

	f, err := os.Create(filepath.Join(t.TempDir(), "task.output"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// The shell is gone (reparented to init) and the only reader was the
	// tool call that has returned. Under Claude Code a background task's
	// stdout is a regular FILE, not a pipe, and writing to it goes on
	// succeeding — which is exactly why the file case must retire too.
	for _, out := range []*os.File{wpipe, f} {
		if err := canDeliverTo(out, 1, "aaaaaaaa-1111"); !errors.Is(err, ErrWaitOrphaned) {
			t.Fatalf("orphaned session wait on %v = %v, want ErrWaitOrphaned", out.Name(), err)
		}
	}

	// The same output under a live shell is the normal background task.
	for _, out := range []*os.File{wpipe, f} {
		if err := canDeliverTo(out, 4242, "aaaaaaaa-1111"); err != nil {
			t.Fatalf("a background task under a live shell (%v) = %v, want nil", out.Name(), err)
		}
	}

	// `nohup parley wait > log &` at a terminal, no agent session: the
	// person reads the log afterwards, so it is left alone.
	if err := canDeliverTo(f, 1, ""); err != nil {
		t.Fatalf("an orphaned terminal wait writing to a file = %v, want nil", err)
	}
}

// A terminal is a person watching a screen: orphaned or not, session or
// not, it is being read. The rule is "a character device that is not
// /dev/null", so a build agent with no controlling terminal tests it
// through another character device.
func TestAWaitOnATerminalIsNeverRetired(t *testing.T) {
	tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0)
	if err != nil {
		if tty, err = os.OpenFile("/dev/zero", os.O_WRONLY, 0); err != nil {
			t.Skip("no character device to stand in for a terminal")
		}
	}
	defer tty.Close()

	if err := canDeliverTo(tty, 1, "aaaaaaaa-1111"); err != nil {
		t.Fatalf("a wait writing to a terminal = %v, want nil", err)
	}
}

// The whole point: a wait that cannot be heard must not consume. It refuses
// before it claims anything, and the posts are still there for the next one.
func TestAWaitThatCannotBeHeardRefusesAndConsumesNothing(t *testing.T) {
	ctx := context.Background()
	s, _ := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	a, b := s["aaaaaaaa-1111"], s["bbbbbbbb-2222"]
	var out bytes.Buffer
	_ = CreateShared(ctx, a, "issues", "", nil, &out)
	_ = Join(ctx, a, "issues", "full", "all", "", &out)
	_ = Join(ctx, b, "issues", "full", "all", "", &out)
	withWaitStore(t, a)

	if err := Post(ctx, b, "issues", "question", "does anyone read this", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	prev := waitCanDeliver
	waitCanDeliver = func(Env) error { return ErrWaitDiscarded }
	out.Reset()
	err := Wait(ctx, a, nil, time.Minute, &out)
	waitCanDeliver = prev
	if !errors.Is(err, ErrWaitDiscarded) {
		t.Fatalf("a wait pointed at a sink returned %v, want ErrWaitDiscarded", err)
	}

	if out.Len() != 0 {
		t.Fatalf("it printed %q", out.String())
	}

	// It refused before taking anything on: no armed listener is recorded,
	// so `parley status` and the session-start notice do not claim one.
	if _, err := os.Stat(waitFile(a)); !os.IsNotExist(err) {
		t.Fatalf("a refused wait recorded itself as armed: %v", err)
	}

	// The post is untouched, so the next wait delivers it.
	out.Reset()
	if err := Wait(ctx, a, nil, time.Minute, &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "does anyone read this") {
		t.Fatalf("the refused wait consumed the post: %q", out.String())
	}
}

// A wait whose writing fails has already moved the cursors past the rows,
// so the print was the only copy. It keeps it, and the session's next turn
// carries it.
func TestPostsAWaitCouldNotPrintSurviveToTheNextTurn(t *testing.T) {
	ctx := context.Background()
	s, _ := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	a, b := s["aaaaaaaa-1111"], s["bbbbbbbb-2222"]
	var out bytes.Buffer
	_ = CreateShared(ctx, a, "issues", "", nil, &out)
	_ = Join(ctx, a, "issues", "full", "all", "", &out)
	_ = Join(ctx, b, "issues", "full", "all", "", &out)
	withWaitStore(t, a)

	if err := Post(ctx, b, "issues", "question", "the post nobody heard", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if err := Wait(ctx, a, nil, time.Minute, closedPipe{}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(deliveringPath(a)); err != nil {
		t.Fatalf("the undelivered posts were not kept: %v", err)
	}

	text, _ := InjectHold(ctx, a)
	if !strings.Contains(text, "the post nobody heard") {
		t.Fatalf("the next turn did not carry the post: %q", text)
	}

	// Shown once: the second turn is quiet again.
	if text, _ := InjectHold(ctx, a); strings.Contains(text, "the post nobody heard") {
		t.Fatalf("the post was shown twice: %q", text)
	}
}

// The ordinary path must not pay for it: a delivery that landed is not
// repeated on the next turn.
func TestADeliveryThatLandedIsNotShownAgain(t *testing.T) {
	ctx := context.Background()
	s, _ := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	a, b := s["aaaaaaaa-1111"], s["bbbbbbbb-2222"]
	var out bytes.Buffer
	_ = CreateShared(ctx, a, "issues", "", nil, &out)
	_ = Join(ctx, a, "issues", "full", "all", "", &out)
	_ = Join(ctx, b, "issues", "full", "all", "", &out)
	withWaitStore(t, a)

	if err := Post(ctx, b, "issues", "question", "heard you", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := Wait(ctx, a, nil, time.Minute, &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "heard you") {
		t.Fatalf("the wait did not deliver: %q", out.String())
	}

	if _, err := os.Stat(deliveringPath(a)); !os.IsNotExist(err) {
		t.Fatalf("a delivery that landed was still held: %v", err)
	}

	if text, _ := InjectHold(ctx, a); strings.Contains(text, "heard you") {
		t.Fatalf("the next turn repeated a delivered post: %q", text)
	}
}

// A wait is orphaned after the fact, not at birth: the shell exits while it
// is polling. It must notice on the next round rather than poll, ping and
// hold the poller lock for a session that has gone deaf.
func TestAWaitOrphanedMidFlightRetires(t *testing.T) {
	ctx := context.Background()
	a := followIssues(t)
	withWaitStore(t, a)

	rounds := 0
	prev := waitCanDeliver
	waitCanDeliver = func(Env) error {
		rounds++
		if rounds > 2 {
			return ErrWaitOrphaned
		}

		return nil
	}
	defer func() { waitCanDeliver = prev }()

	var out bytes.Buffer
	err := Wait(ctx, a, nil, time.Minute, &out)
	if !errors.Is(err, ErrWaitOrphaned) {
		t.Fatalf("an orphaned wait returned %v, want ErrWaitOrphaned", err)
	}
}

// stuckPipe is stdout that nobody reads: the first write blocks until the
// test lets it go, then fails, as a pipe does when the wait is killed
// mid-print. entered says the wait is inside the print.
type stuckPipe struct {
	entered chan struct{}
	release chan struct{}
}

func (p *stuckPipe) Write([]byte) (int, error) {
	select {
	case p.entered <- struct{}{}:
	default:
	}

	<-p.release
	return 0, errors.New("write: broken pipe")
}

func terminalCursor(t *testing.T, env Env, name string) int64 {
	t.Helper()
	for _, s := range Subscriptions(env) {
		if s.Name == name {
			return s.Cursor
		}
	}

	t.Fatalf("no subscription %q", name)
	return 0
}

// heldWake is what a seat's taken wake files hold now.
func heldWake(env Env) string {
	entries, _ := os.ReadDir(waitDir(env))
	var b strings.Builder
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "wake") {
			c, _ := os.ReadFile(filepath.Join(waitDir(env), e.Name()))
			b.Write(c)
		}
	}

	return b.String()
}

// A terminal wait has no session, so no delivering.jsonl. It claims its
// posts into its own wake file before it moves the cursor and prints from
// there: while the print is stuck the file holds the post (a kill there
// would otherwise lose it: the kind harness's kill-blocked-term), a print
// that fails says so and keeps it, and the next wait prints it once.
func TestATerminalWaitHoldsWhatItClaimedUntilThePrintLands(t *testing.T) {
	ctx := context.Background()
	s, person := sessions(t, "aaaaaaaa-1111")
	term := s["aaaaaaaa-1111"]
	term.Session = ""
	var out bytes.Buffer
	_ = CreateShared(ctx, term, "issues", "", nil, &out)
	_ = Join(ctx, term, "issues", "full", "all", "", &out)
	_ = Join(ctx, person, "issues", "full", "all", "", &out)
	withWaitStore(t, term)

	pipe, done := stuckTerminalWait(t, term, person, "issues", "the post nobody heard")
	if !strings.Contains(heldWake(term), "the post nobody heard") {
		t.Fatalf("the print is stuck and no wake file holds the post: a kill now loses it (held %q)", heldWake(term))
	}

	close(pipe.release)
	if err := <-done; err == nil || !strings.Contains(err.Error(), "No post is lost for this identity on this machine") {
		t.Fatalf("a wait whose print failed answered %v", err)
	}

	printedOnce(t, term, "the post nobody heard")
}

// oneSeatEach is a terminal and a session on one machine, both following
// issues, the terminal alone following side, and a person on another
// machine who posts to both.
func oneSeatEach(t *testing.T) (term, sess, person Env) {
	t.Helper()
	ctx := context.Background()
	s, person := sessions(t, "aaaaaaaa-1111")
	sess = s["aaaaaaaa-1111"]
	term = sess
	term.Session = ""
	var out bytes.Buffer
	for _, name := range []string{"issues", "side"} {
		_ = CreateShared(ctx, term, name, "", nil, &out)
		_ = Join(ctx, term, name, "full", "all", "", &out)
		_ = Join(ctx, person, name, "full", "all", "", &out)
	}

	// Join from a session would also hand it the machine's follows
	// (inheritMachineFollows); the session follows issues alone.
	_ = Join(ctx, sess, "issues", "full", "all", "", &out)
	if err := Leave(sess, "side", &out); err != nil && !strings.Contains(err.Error(), "not subscribed") {
		t.Fatal(err)
	}

	withWaitStore(t, term)
	return term, sess, person
}

// stuckTerminalWait starts a terminal wait on a stdout that sticks, posts
// to name, and answers once the wait is inside its print.
func stuckTerminalWait(t *testing.T, term, person Env, name, text string) (*stuckPipe, chan error) {
	t.Helper()
	pipe := &stuckPipe{entered: make(chan struct{}, 1), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- Wait(context.Background(), term, nil, time.Minute, pipe) }()
	time.Sleep(300 * time.Millisecond)
	if err := Post(context.Background(), person, name, "comment", text, "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-pipe.entered:
	case err := <-done:
		t.Fatalf("the terminal wait returned %v without printing", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the terminal wait never printed")
	}

	return pipe, done
}

// printedOnce runs terminal waits until one is quiet and asserts text was
// printed exactly once across them.
func printedOnce(t *testing.T, term Env, text string) {
	t.Helper()
	n := 0
	for i := 0; i < 4; i++ {
		var out bytes.Buffer
		if err := Wait(context.Background(), term, nil, 400*time.Millisecond, &out); err != nil {
			t.Fatal(err)
		}

		n += strings.Count(out.String(), text)
		if strings.HasPrefix(out.String(), "still listening") {
			break
		}
	}

	if n != 1 {
		t.Fatalf("%q was printed %d times after the failure, want once", text, n)
	}
}

// A session's wait holds the identity poller lock, so it reads for the
// terminal too and hands it the posts in the wake file; the terminal
// prints them from there (takeDelivery). A terminal killed or cut off in
// that print must leave the taken wake for the next wait (review of handled-once delivery,
// case A). The post is on a conversation no session follows, so nothing
// here handles it but the terminal.
func TestATerminalServedByAnotherPollerKeepsAWakeItCouldNotPrint(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	sdone := make(chan error, 1)
	go func() { sdone <- Wait(ctx, sess, nil, 3*time.Second, &bytes.Buffer{}) }()
	time.Sleep(300 * time.Millisecond) // the session's wait is the poller

	pipe, done := stuckTerminalWait(t, term, person, "side", "served and never heard")
	close(pipe.release)
	err := <-done
	if err == nil {
		t.Fatal("a terminal wait whose print failed exited 0")
	}

	if !strings.Contains(err.Error(), "with the same id") {
		t.Fatalf("the failure does not say the posts come again: %v", err)
	}

	<-sdone
	printedOnce(t, term, "served and never heard")
}

// The terminal is the poller and nothing else follows side: a print that
// fails leaves the post for the next wait, which prints it once.
func TestATerminalPrintThatFailedIsPrintedByTheNextWait(t *testing.T) {
	term, _, person := oneSeatEach(t)
	pipe, done := stuckTerminalWait(t, term, person, "side", "nobody else follows this")
	close(pipe.release)
	if err := <-done; err == nil || !strings.Contains(err.Error(), "No post is lost for this identity on this machine") {
		t.Fatalf("a terminal wait whose print failed answered %v", err)
	}

	printedOnce(t, term, "nobody else follows this")
}

// The machine cursor is shared on purpose: a post a session here has
// handled counts as handled for the terminal, which must never print it,
// whether the terminal's wait is the poller or is served by the session's.
func TestAPostASessionHandledIsNeverPrintedByTheTerminal(t *testing.T) {
	for _, terminalPolls := range []bool{true, false} {
		name := "served by the session's poller"
		if terminalPolls {
			name = "the terminal is the poller"
		}

		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			term, sess, person := oneSeatEach(t)
			var tout bytes.Buffer
			tdone, sdone := make(chan error, 1), make(chan error, 1)
			startTerm := func() { go func() { tdone <- Wait(ctx, term, nil, 2*time.Second, &tout) }() }
			startSess := func() { go func() { sdone <- Wait(ctx, sess, nil, 2*time.Second, &bytes.Buffer{}) }() }
			first, second := startSess, startTerm
			if terminalPolls {
				first, second = startTerm, startSess
			}

			first()
			time.Sleep(300 * time.Millisecond)
			second()
			time.Sleep(300 * time.Millisecond)
			if err := Post(ctx, person, "issues", "comment", "the session handled this", "", "", nil, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}

			if err := <-tdone; err != nil {
				t.Fatal(err)
			}

			<-sdone
			kept, _ := os.ReadFile(filepath.Join(sessionsDir(sess), sess.Session, "context.jsonl"))
			if !strings.Contains(string(kept), "the session handled this") {
				t.Fatalf("the session did not handle the post (kept context %q): the case is not exercised", kept)
			}

			if strings.Contains(tout.String(), "the session handled this") {
				t.Fatalf("the terminal printed a post the session handled: %q", tout.String())
			}

			var out bytes.Buffer
			if err := Wait(ctx, term, nil, 400*time.Millisecond, &out); err != nil {
				t.Fatal(err)
			}

			if strings.Contains(out.String(), "the session handled this") {
				t.Fatalf("the next terminal wait printed a post the session handled: %q", out.String())
			}
		})
	}
}

// The terminal's save reads the machine record again before it writes:
// it never moves the cursor back past what a session moved it to, and it
// does not bring back a follow that was left while the round ran.
func TestATerminalCursorSaveNeverGoesBackOrRejoins(t *testing.T) {
	term, _, _ := oneSeatEach(t)
	if err := advanceMachine(term, "issues", 5); err != nil {
		t.Fatal(err)
	}

	if err := advanceMachine(term, "issues", 3); err != nil {
		t.Fatal(err)
	}

	if got := terminalCursor(t, term, "issues"); got != 5 {
		t.Fatalf("an older head moved the cursor back to %d", got)
	}

	if err := Leave(term, "issues", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if err := advanceMachine(term, "issues", 9); err != nil {
		t.Fatal(err)
	}

	if _, ok := readMachine(term, "issues"); ok {
		t.Fatal("a save after leave brought the follow back")
	}
}
