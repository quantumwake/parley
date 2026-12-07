package plugin

import (
	"bytes"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A machine that sleeps through a wait's deadline: the monotonic clock
// the lifetime timer runs on stands still, the wall clock moves on. The
// wait still ends on its deadline, said in words, instead of running on
// until the harness kills it with nothing said.
func TestAWaitEndsOnItsDeadlineAfterTheMachineSlept(t *testing.T) {
	clearHosts(t)
	a := followIssues(t)
	var slept atomic.Int64
	prev := waitNow
	waitNow = func() time.Time { return time.Now().Add(time.Duration(slept.Load())) }
	t.Cleanup(func() { waitNow = prev })

	var out bytes.Buffer
	done := goWait(t, a, time.Hour, &out)
	waitUntil(t, func() bool { return WaitLive(a) }, "the wait is running")

	slept.Store(int64(2 * time.Hour)) // the lid was closed for two hours
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the wait ran on past its deadline on the wall clock")
	}
	if !strings.Contains(out.String(), "still listening") {
		t.Fatalf("it ends the usual way, asking to be re-armed: %q", out.String())
	}
}

// A short sleep that leaves the deadline ahead does not end the wait.
func TestAShortSleepDoesNotEndTheWait(t *testing.T) {
	clearHosts(t)
	a := followIssues(t)
	var slept atomic.Int64
	prev := waitNow
	waitNow = func() time.Time { return time.Now().Add(time.Duration(slept.Load())) }
	t.Cleanup(func() { waitNow = prev })

	var out bytes.Buffer
	done := goWait(t, a, time.Hour, &out)
	waitUntil(t, func() bool { return WaitLive(a) }, "the wait is running")

	slept.Store(int64(30 * time.Minute))
	select {
	case err := <-done:
		t.Fatalf("a wait with time left ended: %v %q", err, out.String())
	case <-time.After(3 * WaitPoll):
	}
}
