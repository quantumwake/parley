//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package stdio

import (
	"os"
	"syscall"
)

// newProcessGroup starts the child as the leader of its own process
// group, so killing the group reaches everything it spawned.
func newProcessGroup() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup kills the child's whole group. The group outlives the
// leader's exit while a member lives, so this also clears grandchildren
// left holding a pipe.
func killProcessGroup(p *os.Process) {
	if p == nil {
		return
	}
	if err := syscall.Kill(-p.Pid, syscall.SIGKILL); err != nil {
		_ = p.Kill()
	}
}
