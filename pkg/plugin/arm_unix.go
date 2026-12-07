//go:build !windows

package plugin

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// stopSessionWait ends the wait that holds this session, when its command
// line is parley wait or the rewake hook. A recycled pid is left alone. A
// pid that cannot be checked is logged and left: `parley disarm` still
// holds, because a wait or hook reads the disarmed mark every round.
func stopSessionWait(env Env) error {
	if err := stopWaiterIf(env, func(WaitState) bool { return true }); err != nil {
		logLine(env, "disarm", err.Error())
	}

	return nil
}

// stopWaiterIf ends the waiter wait.json records for this session when
// match accepts its record.
func stopWaiterIf(env Env, match func(WaitState) bool) error {
	w, ok := readWaitState(waitFile(env))
	if !ok || !match(w) {
		return nil
	}

	return signalWaiter(w.PID)
}

// signalWaiter sends SIGTERM to pid when it is a live parley wait or
// rewake hook. It answers an error when the pid's command line cannot be
// read (`ps` refused under a macOS seatbelt, or missing): the caller logs
// it and relies on the marks the waiter reads itself. Tests replace it:
// their waiters run in the test's process.
var signalWaiter = func(pid int) error {
	if !processAlive(pid) {
		return nil
	}

	ours, err := waitCommand(pid)
	if err != nil {
		return fmt.Errorf("cannot check pid %d is parley's (%w); not signalled", pid, err)
	}

	if !ours {
		return nil
	}

	p, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}

	return p.Signal(syscall.SIGTERM)
}

// waitCommand says pid's command line is parley wait or the rewake hook.
// ps exits 1 with no output for a pid that is gone; any other failure
// (it could not run) is an error.
func waitCommand(pid int) (bool, error) {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	var ee *exec.ExitError
	if err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 1 && len(out) == 0) {
		return false, err
	}

	s := string(out)
	return strings.Contains(s, "parley") && (strings.Contains(s, "wait") || strings.Contains(s, "hook rewake")), nil
}
