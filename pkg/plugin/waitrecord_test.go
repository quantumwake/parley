package plugin

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const recordPollerEnv = "PARLEY_TEST_RECORD_POLLER"

func recordEnv(dir string) Env { return Env{DataDir: dir, Session: "aaaaaaaa-1111"} }

// pollRecordForParent is a poller in a process of its own: it reads the
// waiter's record and writes a round's outcome, as each round does, until
// the parent closes its stdin. The pause makes the gap between the read and
// the write in writeWaiterState wide enough for a newer waiter.
func pollRecordForParent(dir string) int {
	env := recordEnv(dir)
	recordPause = func(string) { time.Sleep(3 * time.Millisecond) }
	done := make(chan struct{})
	go func() { _, _ = bufio.NewReader(os.Stdin).ReadString('\n'); close(done) }()
	fmt.Println("polling")
	for n := int64(1); ; n++ {
		select {
		case <-done:
			return 0
		default:
		}

		round, ok := readWaitState(waitFile(env))
		if !ok {
			continue
		}

		round.LastOkMs = n
		if err := writeWaiterState(env, round); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
}

// The poller is one process and a newer hook is another. However their
// writes fall, the record names the newer hook, and a round's outcome still
// reaches it.
func TestARoundNeverPutsAnOlderWaitersRecordBack(t *testing.T) {
	// This poller begins a round as soon as the last one ends, so on a busy
	// machine a waiter can miss the lock for seconds. A waiter that gives up
	// is another test's subject (TestARecordWhoseLockIsHeld).
	was := waitRecordLockWait
	waitRecordLockWait = time.Minute
	t.Cleanup(func() { waitRecordLockWait = was })

	dir := t.TempDir()
	env := recordEnv(dir)
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), recordPollerEnv+"="+dir)
	cmd.Stderr = os.Stderr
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

	defer func() {
		_ = stdin.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("the poller: %v", err)
		}
	}()

	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || strings.TrimSpace(line) != "polling" {
		t.Fatalf("the poller did not start: %q %v", line, err)
	}

	for started := int64(1); started <= 20; started++ {
		if err := recordWaiter(env, WaitState{PID: os.Getpid(), StartedMs: started, Rewake: true}); err != nil {
			t.Fatal(err)
		}

		// Until a round that began after this record has written to it.
		seen := map[int64]bool{}
		for end := time.Now().Add(10 * time.Second); len(seen) < 3; time.Sleep(time.Millisecond) {
			w, ok := readWaitState(waitFile(env))
			if !ok || w.StartedMs != started {
				t.Fatalf("the record is of waiter %d (read: %v), and the newest is %d", w.StartedMs, ok, started)
			}

			if time.Now().After(end) {
				t.Fatal("no round's outcome reached the record")
			}

			if w.LastOkMs != 0 {
				seen[w.LastOkMs] = true
			}
		}
	}
}

// With the lock held by another, a round leaves its outcome out and a waiter
// still records itself. Neither waits for longer than the bound.
func TestARecordWhoseLockIsHeld(t *testing.T) {
	env := recordEnv(t.TempDir())
	was := waitRecordLockWait
	waitRecordLockWait = 50 * time.Millisecond
	t.Cleanup(func() { waitRecordLockWait = was })
	if err := recordWaiter(env, WaitState{PID: 1, StartedMs: 1}); err != nil {
		t.Fatal(err)
	}

	release, err := lockWaitRecord(env)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	if err := writeWaiterState(env, WaitState{PID: 1, StartedMs: 1, LastOkMs: 9}); !errors.Is(err, errLocked) {
		t.Errorf("a round with no lock: %v", err)
	}

	if err := recordWaiter(env, WaitState{PID: 1, StartedMs: 2}); err != nil {
		t.Errorf("a waiter with no lock: %v", err)
	}

	if w, _ := readWaitState(waitFile(env)); w.StartedMs != 2 || w.LastOkMs != 0 {
		t.Errorf("the record is %+v", w)
	}
}

// A lock file that cannot be opened is not a lock that another holds: the
// waiter and each round write without it.
func TestARecordWhoseLockCannotBeOpened(t *testing.T) {
	env := recordEnv(t.TempDir())
	if err := os.MkdirAll(filepath.Join(waitDir(env), "record.lock"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := recordWaiter(env, WaitState{PID: 2, StartedMs: 2}); err != nil {
		t.Errorf("the waiter: %v", err)
	}

	if err := writeWaiterState(env, WaitState{PID: 2, StartedMs: 2, LastOkMs: 9}); err != nil {
		t.Errorf("the round: %v", err)
	}

	if w, _ := readWaitState(waitFile(env)); w.StartedMs != 2 || w.LastOkMs != 9 {
		t.Errorf("the record is %+v", w)
	}
}

// Two parts of one process write one file at the same time: each write
// lands whole, and no temporary file is left.
func TestTwoWritesInOneProcessDoNotShareATemporaryFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.json")
	var wg sync.WaitGroup
	for n := range 8 {
		wg.Go(func() {
			for range 50 {
				if err := writeJSONFile(path, map[string]string{"n": strings.Repeat(fmt.Sprint(n), 200*(n+1))}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()

	if left, _ := filepath.Glob(path + ".tmp*"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// The same through the hook itself. One round stops between its read and its
// write until the older hook has ended and the newer one has had time to
// record itself. The newer hook's record must be the one that stays.
func TestAHookThatStartsDuringARoundKeepsItsRecord(t *testing.T) {
	var armed atomic.Bool
	inRound, goOn := make(chan struct{}), make(chan struct{})
	recordPause = func(session string) {
		if session == "aaaaaaaa-1111" && armed.CompareAndSwap(true, false) {
			close(inRound)
			<-goOn
		}
	}
	t.Cleanup(func() { recordPause = nil })
	a, machine, _ := rewakeSetup(t)
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	goListen(t, machine)
	older := goRewake(t, a, "Stop")
	waitUntil(t, func() bool { return hookWaiting(a) }, "the first hook waits")
	before, _ := readWaitState(waitFile(a))
	armed.Store(true)
	<-inRound
	goRewake(t, a, "Stop")
	if c := older.exit(t, 10*time.Second); c != 0 {
		t.Fatalf("the replaced hook: exit %d", c)
	}

	time.Sleep(300 * time.Millisecond)
	close(goOn)
	waitUntil(t, func() bool {
		w, ok := readWaitState(waitFile(a))
		return ok && w.StartedMs > before.StartedMs && w.LastOkMs != 0
	}, "the newer hook's record, with a round's outcome")
}
