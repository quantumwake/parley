//go:build unix

package seat

import (
	"strconv"
	"syscall"
	"testing"
	"time"
)

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func TestStopEndsWhatTheAgentStarted(t *testing.T) {
	each(t, func(t *testing.T, d Driver, spec Spec) {
		r := start(t, d, spec)
		says(t, r, "leave a child", "got leave a child")
		pid, _ := strconv.Atoi(readIn(t, spec, "child"))
		if err := r.Stop(); err != nil {
			t.Fatal(err)
		}

		for end := time.Now().Add(5 * time.Second); alive(pid); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("its child %d runs on", pid)
			}
		}
	})
}
