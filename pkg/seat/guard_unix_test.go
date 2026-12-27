//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package seat

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// stranger gives a process, and a channel that closes at its end.
func stranger(t *testing.T) (pid int, ended <-chan struct{}) {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	return cmd.Process.Pid, done
}

func endsIn(ended <-chan struct{}, d time.Duration) bool {
	select {
	case <-ended:
		return true
	case <-time.After(d):
		return false
	}
}

// The id of a process is used again when the process is gone. The new one has
// another start.
func TestTheGuardSparesAProcessThatTookTheIDOfAnother(t *testing.T) {
	pid, ended := stranger(t)
	born := startOf(pid)
	if born == "" {
		t.Fatal("it has no start")
	}

	family{pid: "Thu Jan 1 00:00:00 1970"}.end(1 << 30)
	killTree(pid, "Thu Jan 1 00:00:00 1970")
	killTree(pid, "")
	if endsIn(ended, 200*time.Millisecond) {
		t.Fatal("it ended a process of another")
	}

	family{pid: born}.end(1 << 30)
	if !endsIn(ended, 5*time.Second) {
		t.Error("it runs on")
	}
}

func TestAGuardThatStaysIsKilled(t *testing.T) {
	pid, ended := stranger(t)
	killTree(pid, startOf(pid))
	if !endsIn(ended, 5*time.Second) {
		t.Error("it runs on")
	}
}
