//go:build unix

package plugin

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Three listeners, each a process. The middle one is stopped after it
// claimed, and goes on when the newest has the session. The newest keeps it.
func TestAStoppedListenerDoesNotTakeTheSessionFromTheNewest(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111")
	env := s["aaaaaaaa-1111"]
	follow(t, env, "issues")
	start := func() (*exec.Cmd, chan struct{}) {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), waitProcessEnv+"="+env.DataDir)
		out, err := os.CreateTemp(t.TempDir(), "out") // a wait refuses /dev/null
		if err != nil {
			t.Fatal(err)
		}

		defer func() { _ = out.Close() }()
		cmd.Stdout, cmd.Stderr = out, os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}

		ended := make(chan struct{})
		go func() { _ = cmd.Wait(); close(ended) }()
		t.Cleanup(func() { _ = cmd.Process.Kill(); <-ended })
		return cmd, ended
	}
	holds := func(cmd *exec.Cmd) bool {
		w, ok := readWaitState(waitFile(env))
		return ok && w.PID == cmd.Process.Pid && waitHeld(waitDir(env))
	}

	oldest, _ := start()
	waitUntil(t, func() bool { return holds(oldest) }, "the oldest has the session")
	if w, _ := readWaitState(waitFile(env)); w.SinceNs == 0 || w.SinceNs/int64(time.Millisecond) > w.StartedMs {
		t.Fatalf("the record says it began at %d ns, and had the session at %d ms", w.SinceNs, w.StartedMs)
	}

	middle, middleEnded := start()
	waitUntil(t, func() bool { return strings.HasPrefix(readClaim(env), fmt.Sprintf("%d-", middle.Process.Pid)) }, "the middle one claims")
	if err := middle.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}

	newest, newestEnded := start()
	waitUntil(t, func() bool { return holds(newest) }, "the newest has the session")
	if err := middle.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}

	select {
	case <-middleEnded: // at its limit
	case <-newestEnded:
		t.Fatal("the newest gave the session away")
	case <-time.After(60 * time.Second):
		t.Fatal("the middle one did not end")
	}

	if !holds(newest) {
		t.Fatal("the newest does not have the session")
	}
}
