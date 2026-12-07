package plugin

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A session's prompt inject and the terminal's wait and read race on one
// follow, round after round, while posts arrive. Each post is handled exactly
// once between them: printed by the terminal or handed to the session,
// never both, never neither.
func TestASessionInjectAndATerminalWaitHandleEachPostOnce(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	const rounds, perRound = 6, 8
	var mu sync.Mutex
	var seen strings.Builder
	saw := func(s string) {
		mu.Lock()
		seen.WriteString(s)
		mu.Unlock()
	}

	for r := 0; r < rounds; r++ {
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			n := 0
			for {
				select {
				case <-stop:
					return
				default:
				}

				// The terminal handles posts two ways: a wait, and a
				// `parley read` that moves the cursor.
				var out bytes.Buffer
				if n++; n%3 == 0 {
					_ = Read(ctx, term, "issues", -1, false, 0, &out)
				} else {
					_ = Wait(ctx, term, nil, 150*time.Millisecond, &out)
				}
				saw(out.String())
			}
		}()
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}

				saw(Inject(ctx, sess))
				time.Sleep(5 * time.Millisecond)
			}
		}()

		for i := 0; i < perRound; i++ {
			if err := Post(ctx, person, "issues", "comment", fmt.Sprintf("race-r%02dp%02d-end", r, i), "", "", nil, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}

			time.Sleep(15 * time.Millisecond)
		}

		time.Sleep(300 * time.Millisecond)
		close(stop)
		wg.Wait()
	}

	// What is left is still one reader's to take.
	for i := 0; i < 3; i++ {
		saw(Inject(ctx, sess))
		var out bytes.Buffer
		_ = Wait(ctx, term, nil, 200*time.Millisecond, &out)
		saw(out.String())
	}

	all := seen.String()
	for r := 0; r < rounds; r++ {
		for i := 0; i < perRound; i++ {
			text := fmt.Sprintf("race-r%02dp%02d-end", r, i)
			if n := strings.Count(all, text); n != 1 {
				t.Errorf("%s was handled %d times, want exactly once", text, n)
			}
		}
	}
}

// A hook that cannot have the handled lock gives up within the bound,
// takes nothing and moves nothing; the post is there for the next turn.
func TestAHookNeverWaitsPastTheHandledLockBound(t *testing.T) {
	ctx := context.Background()
	_, sess, person := oneSeatEach(t)
	prev := handledLockWait
	handledLockWait = 300 * time.Millisecond
	t.Cleanup(func() { handledLockWait = prev })

	if err := Post(ctx, person, "issues", "comment", "wait your turn", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	release, ok := lockHandled(context.Background(), sess)
	if !ok {
		t.Fatal("could not take the handled lock")
	}

	start := time.Now()
	got := Inject(ctx, sess)
	took := time.Since(start)
	release()
	if took > handledLockWait+time.Second {
		t.Fatalf("the hook waited %s for a lock bounded at %s", took, handledLockWait)
	}

	if strings.Contains(got, "wait your turn") {
		t.Fatalf("the hook delivered without the lock: %q", got)
	}

	if got := Inject(ctx, sess); !strings.Contains(got, "wait your turn") {
		t.Fatalf("the post was not there for the next turn: %q", got)
	}
}

// The terminal is behind; a session joins the conversation. It starts at
// the machine cursor, not the head, so the backlog is handed to exactly one
// reader here: the session or the terminal, never neither (review of handled-once delivery,
// finding 1, with one post arriving after the join, which a session's save
// used to carry the terminal past the backlog with).
func TestASessionJoiningLeavesNoBacklogToNobody(t *testing.T) {
	ctx := context.Background()
	s, person := sessions(t, "aaaaaaaa-1111")
	sess := s["aaaaaaaa-1111"]
	term := sess
	term.Session = ""
	var out bytes.Buffer
	_ = CreateShared(ctx, term, "issues", "", nil, &out)
	_ = Join(ctx, term, "issues", "full", "all", "", &out)
	_ = Join(ctx, person, "issues", "full", "all", "", &out)
	withWaitStore(t, term)
	for i := 0; i < 3; i++ {
		if err := Post(ctx, person, "issues", "comment", fmt.Sprintf("backlog-%d-end", i), "", "", nil, &out); err != nil {
			t.Fatal(err)
		}
	}

	if err := Join(ctx, sess, "issues", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}

	if err := Post(ctx, person, "issues", "comment", "fresh-one-end", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	var all strings.Builder
	all.WriteString(Inject(ctx, sess))
	for i := 0; i < 2; i++ {
		var w bytes.Buffer
		if err := Wait(ctx, term, nil, 300*time.Millisecond, &w); err != nil {
			t.Fatal(err)
		}

		all.WriteString(w.String())
	}

	for _, text := range []string{"backlog-0-end", "backlog-1-end", "backlog-2-end", "fresh-one-end"} {
		if n := strings.Count(all.String(), text); n != 1 {
			t.Errorf("%s was handled %d times between the session and the terminal, want once", text, n)
		}
	}
}

// A session whose cursor is past the machine cursor (a gap nobody here has
// handled) does not carry the terminal across the gap when it saves.
func TestASessionAheadOfTheMachineCursorDoesNotMoveIt(t *testing.T) {
	term, sess, _ := oneSeatEach(t)
	s := Subscriptions(sess)[0]
	s.Cursor = 9
	if err := saveHandled(sess, s, 7, nil); err != nil {
		t.Fatal(err)
	}

	if got := terminalCursor(t, term, "issues"); got != 0 {
		t.Fatalf("a session that read from 7 moved the machine cursor from 0 to %d, across rows nobody handled", got)
	}

	s.Cursor = 4
	if err := saveHandled(sess, s, 0, []int64{3}); err != nil {
		t.Fatal(err)
	}

	if got := terminalCursor(t, term, "issues"); got != 2 {
		t.Fatalf("a session that dropped row 3 moved the machine cursor to %d, want 2 (just before it)", got)
	}
}

// A terminal `parley read` handles what it shows: a session here is not
// handed it after, and what a session handled first is not shown by the
// terminal's next read.
func TestATerminalReadAndASessionHandleEachPostOnce(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	post := func(text string) {
		t.Helper()
		if err := Post(ctx, person, "issues", "comment", text, "", "", nil, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}

	post("read-by-the-terminal")
	var out bytes.Buffer
	if err := Read(ctx, term, "issues", -1, false, 0, &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "read-by-the-terminal") {
		t.Fatalf("the terminal's read did not show the post: %q", out.String())
	}

	if got := Inject(ctx, sess); strings.Contains(got, "read-by-the-terminal") {
		t.Fatalf("the session was handed a post the terminal read: %q", got)
	}

	post("handled-by-the-session")
	if got := Inject(ctx, sess); !strings.Contains(got, "handled-by-the-session") {
		t.Fatalf("the session was not handed the post: %q", got)
	}

	out.Reset()
	if err := Read(ctx, term, "issues", -1, false, 0, &out); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(out.String(), "handled-by-the-session") {
		t.Fatalf("the terminal's read showed a post the session handled: %q", out.String())
	}

	if left, _ := os.ReadDir(waitDir(term)); hasPrefix(left, "wake.taking") {
		t.Fatalf("a read that printed left its held copy: %v", left)
	}
}

// A read that cannot have the handled lock in time shows the rows as a
// peek, says so, and moves nothing.
func TestAReadWithoutTheHandledLockMovesNothing(t *testing.T) {
	ctx := context.Background()
	term, _, person := oneSeatEach(t)
	prev := handledLockWait
	handledLockWait = 200 * time.Millisecond
	t.Cleanup(func() { handledLockWait = prev })
	if err := Post(ctx, person, "issues", "comment", "not yet yours", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	before := terminalCursor(t, term, "issues")
	release, ok := lockHandled(context.Background(), term)
	if !ok {
		t.Fatal("could not take the handled lock")
	}

	var out bytes.Buffer
	err := Read(ctx, term, "issues", -1, false, 0, &out)
	release()
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "cursor unchanged") {
		t.Fatalf("the read did not say the cursor stayed: %q", out.String())
	}

	if got := terminalCursor(t, term, "issues"); got != before {
		t.Fatalf("a read without the lock moved the cursor to %d (from %d)", got, before)
	}
}

func hasPrefix(entries []os.DirEntry, prefix string) bool {
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			return true
		}
	}

	return false
}

// handledLockHolderEnv makes the test binary, run by
// TestTheHandledLockExcludesAnotherProcess, a process that holds the
// handled lock of the data dir it names until its stdin closes.
const handledLockHolderEnv = "PARLEY_TEST_HOLD_HANDLED_LOCK"

func holdHandledLockForParent(dir string) int {
	release, ok := lockHandled(context.Background(), Env{DataDir: dir})
	if !ok {
		return 2
	}

	fmt.Println("held")
	_, _ = io.ReadAll(os.Stdin)
	release()
	return 0
}

// The handled lock is a lock between processes, not goroutines: while a
// second process holds it, this one gives up within the bound, and has it
// once the other lets go.
func TestTheHandledLockExcludesAnotherProcess(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), handledLockHolderEnv+"="+dir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "held" {
		t.Fatalf("the other process did not take the lock: %q %v", line, err)
	}

	prev := handledLockWait
	handledLockWait = 300 * time.Millisecond
	t.Cleanup(func() { handledLockWait = prev })
	start := time.Now()
	if release, ok := lockHandled(context.Background(), Env{DataDir: dir}); ok {
		release()
		t.Fatal("two processes held the handled lock at once")
	}

	if took := time.Since(start); took > handledLockWait+time.Second {
		t.Fatalf("waited %s for a lock bounded at %s", took, handledLockWait)
	}

	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the holder: %v", err)
	}

	release, ok := lockHandled(context.Background(), Env{DataDir: dir})
	if !ok {
		t.Fatal("the lock was not free once the other process let go")
	}

	release()
}

// A lock wait also ends with the caller's context: a hook whose budget is
// spent does not wait out the bound.
func TestTheHandledLockWaitEndsWithTheContext(t *testing.T) {
	env := Env{DataDir: t.TempDir()}
	release, ok := lockHandled(context.Background(), env)
	if !ok {
		t.Fatal("could not take the lock")
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, ok := lockHandled(ctx, env); ok {
		t.Fatal("took a held lock")
	}

	if took := time.Since(start); took > time.Second {
		t.Fatalf("waited %s past a context that ended at 100ms", took)
	}
}

// What the terminal printed is not handed to a session's own wait: not
// woken on, not kept for its next prompt (a session round reads the
// terminal's claims in fanoutRows).
func TestASessionWaitSkipsWhatTheTerminalPrinted(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	if err := Post(ctx, person, "issues", "comment", "the terminal had this", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	var tout bytes.Buffer
	if err := Wait(ctx, term, nil, time.Minute, &tout); err != nil || !strings.Contains(tout.String(), "the terminal had this") {
		t.Fatalf("the terminal did not print it: %v %q", err, tout.String())
	}

	var sout bytes.Buffer
	if err := Wait(ctx, sess, nil, 400*time.Millisecond, &sout); err != nil {
		t.Fatal(err)
	}

	kept, _ := os.ReadFile(contextPath(sess))
	if strings.Contains(sout.String()+string(kept), "the terminal had this") {
		t.Fatalf("the session's wait took a post the terminal printed: woke %q, kept %q", sout.String(), kept)
	}
}

// twoSessionsAndATerminal: session a follows issues only and is the
// poller; session b and the terminal follow side, which a does not.
func twoSessionsAndATerminal(t *testing.T) (term, a, b, person Env) {
	t.Helper()
	ctx := context.Background()
	s, person := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	a, b = s["aaaaaaaa-1111"], s["bbbbbbbb-2222"]
	term = a
	term.Session = ""
	var out bytes.Buffer
	for _, name := range []string{"issues", "side"} {
		_ = CreateShared(ctx, term, name, "", nil, &out)
		_ = Join(ctx, term, name, "full", "all", "", &out)
		_ = Join(ctx, person, name, "full", "all", "", &out)
	}

	_ = Join(ctx, a, "issues", "full", "all", "", &out)
	_ = Join(ctx, b, "side", "full", "all", "", &out)
	withWaitStore(t, term)
	return term, a, b, person
}

// A terminal served by a session's poller claims what it is handed: another
// session following that conversation is not handed it too.
func TestAServedTerminalClaimsWhatItIsHanded(t *testing.T) {
	ctx := context.Background()
	term, a, b, person := twoSessionsAndATerminal(t)
	adone := make(chan error, 1)
	go func() { adone <- Wait(ctx, a, nil, 3*time.Second, &bytes.Buffer{}) }()
	time.Sleep(300 * time.Millisecond) // a's wait is the poller

	tdone := make(chan error, 1)
	var tout bytes.Buffer
	go func() { tdone <- Wait(ctx, term, nil, time.Minute, &tout) }()
	time.Sleep(300 * time.Millisecond)
	if err := Post(ctx, person, "side", "comment", "served to the terminal", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if err := <-tdone; err != nil || !strings.Contains(tout.String(), "served to the terminal") {
		t.Fatalf("the served terminal did not print it: %v %q", err, tout.String())
	}

	<-adone
	if got := Inject(ctx, b); strings.Contains(got, "served to the terminal") {
		t.Fatalf("session b was handed a post the served terminal printed: %q", got)
	}
}

// A served terminal's wake that cannot be written moves no cursor: the
// post is printed once the write works again.
func TestAServedWakeThatCannotBeWrittenMovesNoCursor(t *testing.T) {
	ctx := context.Background()
	term, a, _, person := twoSessionsAndATerminal(t)
	var failing atomic.Bool
	failing.Store(true)
	prev := writeFile
	writeFile = func(path string, b []byte, perm os.FileMode) error {
		if failing.Load() && strings.Contains(filepath.Base(path), ".wake.tmp") {
			return errors.New("no space left on device")
		}

		return prev(path, b, perm)
	}
	t.Cleanup(func() { writeFile = prev })

	adone := make(chan error, 1)
	go func() { adone <- Wait(ctx, a, nil, 4*time.Second, &bytes.Buffer{}) }()
	time.Sleep(300 * time.Millisecond) // a's wait is the poller

	tdone := make(chan error, 1)
	var tout bytes.Buffer
	go func() { tdone <- Wait(ctx, term, nil, time.Minute, &tout) }()
	time.Sleep(300 * time.Millisecond)
	if err := Post(ctx, person, "side", "comment", "the wake would not write", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	time.Sleep(time.Second)
	if got := terminalCursor(t, term, "side"); got != 0 {
		t.Fatalf("a wake that was never written moved the terminal's cursor to %d", got)
	}

	failing.Store(false)
	if err := <-tdone; err != nil || strings.Count(tout.String(), "the wake would not write") != 1 {
		t.Fatalf("once the write worked the terminal printed %q (%v), want the post once", tout.String(), err)
	}

	<-adone
}

// The terminal's cursor save reads the machine record again: a session
// that moved it further during the round is not moved back, and a follow
// left during the round is not brought back.
func TestTheTerminalsCommitNeverWritesBackItsSnapshot(t *testing.T) {
	term, _, _ := oneSeatEach(t)
	snapshot := Subscriptions(term)
	wt := &waitSession{env: term, subs: snapshot, heads: map[string]int64{"issues": 3}}
	m, _ := readMachine(term, "issues")
	m.Cursor = 5
	if err := writeJSONFile(subFile(term, "issues"), m); err != nil {
		t.Fatal(err)
	}

	if err := commitWaiterCursors(wt); err != nil {
		t.Fatal(err)
	}

	if got := terminalCursor(t, term, "issues"); got != 5 {
		t.Fatalf("the commit wrote its snapshot's 3 over the machine's 5: %d", got)
	}

	if err := Leave(term, "issues", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	wt = &waitSession{env: term, subs: snapshot, heads: map[string]int64{"issues": 9}}
	if err := commitWaiterCursors(wt); err != nil {
		t.Fatal(err)
	}

	if _, ok := readMachine(term, "issues"); ok {
		t.Fatal("a commit after leave brought the follow back")
	}
}

// A session's read does not show what the terminal here already printed.
func TestASessionReadSkipsWhatTheTerminalPrinted(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	if err := Post(ctx, person, "issues", "comment", "printed at the terminal", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	var tout bytes.Buffer
	if err := Wait(ctx, term, nil, time.Minute, &tout); err != nil || !strings.Contains(tout.String(), "printed at the terminal") {
		t.Fatalf("the terminal did not print it: %v %q", err, tout.String())
	}

	var out bytes.Buffer
	if err := Read(ctx, sess, "issues", -1, false, 0, &out); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(out.String(), "printed at the terminal") {
		t.Fatalf("the session's read showed a post the terminal printed: %q", out.String())
	}
}

// A terminal read whose print is cut off leaves its held copy, and the
// terminal's next wait prints the post.
func TestATerminalReadCutOffIsPrintedByTheNextWait(t *testing.T) {
	ctx := context.Background()
	term, _, person := oneSeatEach(t)
	if err := Post(ctx, person, "side", "comment", "the read was cut off", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if err := Read(ctx, term, "side", -1, false, 0, closedPipe{}); err == nil {
		t.Fatal("a read whose print failed answered nil")
	}

	var out bytes.Buffer
	if err := Wait(ctx, term, nil, 3*time.Second, &out); err != nil {
		t.Fatal(err)
	}

	if strings.Count(out.String(), "the read was cut off") != 1 {
		t.Fatalf("the next wait printed %q, want the post once", out.String())
	}
}

// seen makes sess a live seat: a hook ran for it just now.
func seen(t *testing.T, sess Env) {
	t.Helper()
	if err := writeJSONFile(presencePath(sess), presenceFile{State: "working", AtMs: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
}

// A post addressed to a live session's handle here, in a conversation it
// follows and has not read to, is that session's: the terminal leaves it,
// and the session is handed it.
func TestAPostToASessionsHandleIsNeverTheTerminals(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	if _, err := SetParticipant(sess, "triager"); err != nil {
		t.Fatal(err)
	}

	seen(t, sess)

	if err := Post(ctx, person, "issues", "comment", "for the triager only", "triager", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	var tout bytes.Buffer
	if err := Wait(ctx, term, nil, 400*time.Millisecond, &tout); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(tout.String(), "for the triager only") {
		t.Fatalf("the terminal took a post addressed to a session here: %q", tout.String())
	}

	if got := Inject(ctx, sess); !strings.Contains(got, "for the triager only") {
		t.Fatalf("the session it was addressed to was not handed it: %q", got)
	}
}

// A digest session drops chatter; what it dropped is nobody's here yet, so
// the terminal prints it.
func TestWhatADigestSessionDroppedIsTheTerminals(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	if err := Join(ctx, sess, "issues", "digest", "all", "", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if err := Post(ctx, person, "issues", "comment", "chatter a digest drops", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if got := Inject(ctx, sess); strings.Contains(got, "chatter a digest drops") {
		t.Fatalf("a digest session was handed chatter: %q", got)
	}

	var tout bytes.Buffer
	if err := Wait(ctx, term, nil, time.Minute, &tout); err != nil {
		t.Fatal(err)
	}

	if strings.Count(tout.String(), "chatter a digest drops") != 1 {
		t.Fatalf("the terminal printed %q, want the dropped post once", tout.String())
	}
}

// A post left to a live session is settled once that session reads it:
// the terminal never prints it, then or later.
func TestALeftPostTheSessionReadIsNeverTheTerminals(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	if _, err := SetParticipant(sess, "triager"); err != nil {
		t.Fatal(err)
	}

	seen(t, sess)
	if err := Post(ctx, person, "issues", "comment", "left-then-read", "triager", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	var all strings.Builder
	var w bytes.Buffer
	_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
	all.WriteString(w.String())
	if got := Inject(ctx, sess); !strings.Contains(got, "left-then-read") {
		t.Fatalf("the session was not handed its post: %q", got)
	}

	w.Reset()
	_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
	all.WriteString(w.String())
	if strings.Contains(all.String(), "left-then-read") {
		t.Fatalf("the terminal printed a post its session read: %q", all.String())
	}

	if left := leftPositions(term, Subscriptions(term)[0]); len(left) != 0 {
		t.Fatalf("a settled post is still left: %v", left)
	}
}

// A post left to a session that then goes, unread, is the terminal's: the
// terminal's cursor passed it, and a later round takes it.
func TestALeftPostIsTheTerminalsOnceItsSessionGoes(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	if _, err := SetParticipant(sess, "triager"); err != nil {
		t.Fatal(err)
	}

	seen(t, sess)
	if err := Post(ctx, person, "issues", "comment", "left-then-gone", "triager", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	var w bytes.Buffer
	_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
	if strings.Contains(w.String(), "left-then-gone") {
		t.Fatalf("the terminal took a post left to a live session: %q", w.String())
	}

	if got := terminalCursor(t, term, "issues"); got < 1 {
		t.Fatalf("the terminal's cursor did not pass the post it left (%d)", got)
	}

	_ = os.Remove(presencePath(sess)) // the session is gone
	var all strings.Builder
	for i := 0; i < 2; i++ {
		w.Reset()
		_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
		all.WriteString(w.String())
	}

	if n := strings.Count(all.String(), "left-then-gone"); n != 1 {
		t.Fatalf("once its session was gone the terminal printed the post %d times, want once: %q", n, all.String())
	}
}

// A session's claim whose session died before its cursor moved does not
// keep the post from the terminal.
func TestAClaimOfAGoneSessionThatNeverReadIsNotHeld(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	if err := Post(ctx, person, "issues", "comment", "claimed-and-dropped", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	sub := Subscriptions(sess)[0]
	if err := claimHandled(sess, []pendingPost{{sub: sub, pos: 1}}); err != nil {
		t.Fatal(err)
	}

	var w bytes.Buffer
	if err := Wait(ctx, term, nil, time.Minute, &w); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(w.String(), "claimed-and-dropped") {
		t.Fatalf("a gone session's unread claim kept the post from the terminal: %q", w.String())
	}
}

// A poller serving the wait of an older parley appends to its `wake`,
// which that wait reads; a current wait gets a file of its own.
func TestAnOlderWaiterIsHandedTheWakeFileItReads(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111")
	b := s["aaaaaaaa-1111"]
	old := &waitSession{env: b, state: WaitState{}}
	if err := handWake(old, "for the old wait\n"); err != nil {
		t.Fatal(err)
	}

	if got, err := os.ReadFile(wakeFile(b)); err != nil || string(got) != "for the old wait\n" {
		t.Fatalf("the older wait's wake file holds %q (%v)", got, err)
	}

	cur := &waitSession{env: b, state: WaitState{WakeFiles: true}}
	if err := handWake(cur, "for the new wait\n"); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := takeDelivery(b, &out); !errors.Is(err, errWakePrinted) || out.String() != "for the old wait\nfor the new wait\n" {
		t.Fatalf("take: %v, printed %q", err, out.String())
	}
}

// Two takes of one seat at once print each wake once between them.
func TestTwoTakesPrintAWakeOnce(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111")
	b := s["aaaaaaaa-1111"]
	for i := 0; i < 50; i++ {
		if err := writeWake(b, fmt.Sprintf("wake-%02d-end\n", i)); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var all strings.Builder
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out bytes.Buffer
			_ = takeDelivery(b, &out)
			mu.Lock()
			all.WriteString(out.String())
			mu.Unlock()
		}()
	}

	wg.Wait()
	for i := 0; i < 50; i++ {
		if n := strings.Count(all.String(), fmt.Sprintf("wake-%02d-end", i)); n != 1 {
			t.Fatalf("wake-%02d printed %d times by two takes, want once", i, n)
		}
	}
}

// A take that died mid-way left its file (<path>.taken.<pid>.<n>); the next
// drain adopts it.
func TestAStrandedTakeIsAdopted(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111")
	b := s["aaaaaaaa-1111"]
	if err := os.MkdirAll(filepath.Dir(deliveringPath(b)), 0o700); err != nil {
		t.Fatal(err)
	}

	stranded := deliveringPath(b) + ".taken.0.7"
	if err := os.WriteFile(stranded, []byte(`"- [issues] a post a crash left"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := drainDelivery(b)
	if len(got) != 1 || !strings.Contains(got[0], "a post a crash left") {
		t.Fatalf("drained %q", got)
	}

	if _, err := os.Stat(stranded); !os.IsNotExist(err) {
		t.Fatalf("the stranded take is still there: %v", err)
	}
}

// The sweep removes an old temporary file, and leaves the terminal's
// wakes whatever their age.
func TestTheSweepTidiesTempFilesAndKeepsTheTerminalsWakes(t *testing.T) {
	term, _, _ := oneSeatEach(t)
	if err := writeWake(term, "the terminal's only copy\n"); err != nil {
		t.Fatal(err)
	}

	tmp := filepath.Join(waitDir(term), ".wake.tmp424242")
	if err := os.WriteFile(tmp, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}

	old := time.Now().Add(-30 * 24 * time.Hour)
	entries, _ := os.ReadDir(waitDir(term))
	for _, e := range entries {
		_ = os.Chtimes(filepath.Join(waitDir(term), e.Name()), old, old)
	}

	lastSweep.Store(0)
	sweepSeats(term)
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatalf("an old temporary file was kept: %v", err)
	}

	var out bytes.Buffer
	if err := takeDelivery(term, &out); !errors.Is(err, errWakePrinted) || !strings.Contains(out.String(), "the terminal's only copy") {
		t.Fatalf("the sweep removed the terminal's wake: %v %q", err, out.String())
	}
}
