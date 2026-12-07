//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package stdio_test

import (
	"context"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/ext"
	"github.com/quantumwake/parley/pkg/ext/stdio"
)

func grandchild(t *testing.T, r *rig, args ...string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(verb(t, r.h, "orphan", args...)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	return pid
}

func gone(pid int) bool {
	return syscall.Kill(pid, 0) != nil
}

// A grandchild holding stdout must not hide the extension's exit.
func TestAnExitIsSeenWhileAGrandchildHoldsStdout(t *testing.T) {
	r := startStdio(t, ext.Options{}, stdio.Spec{})
	pid := grandchild(t, r, "exit")

	start := time.Now()
	eventually(t, "the exit is seen", func() bool { return r.h.Stats()[0].Down })
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the exit took %s to see", d)
	}
	if s := r.h.Stats()[0]; !strings.Contains(s.Reason, "exit status 4") {
		t.Fatalf("reason %q", s.Reason)
	}
	eventually(t, "the grandchild is killed with the group", func() bool { return gone(pid) })
}

// Close is bounded however the extension's children behave.
func TestCloseIsBoundedWhileAGrandchildHoldsStdout(t *testing.T) {
	r := startStdio(t, ext.Options{}, stdio.Spec{KillGrace: 500 * time.Millisecond})
	pid := grandchild(t, r)

	start := time.Now()
	_ = r.h.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("close took %s", d)
	}
	select {
	case <-r.client.Done():
	case <-time.After(time.Second):
		t.Fatal("the client never finished")
	}
	eventually(t, "the grandchild is killed with the group", func() bool { return gone(pid) })
	if _, ok := r.h.AuthToken(context.Background(), ext.AuthRequest{}); ok {
		t.Fatal("a closed host answers null")
	}
}
