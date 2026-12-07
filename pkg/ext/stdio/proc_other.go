//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package stdio

import (
	"os"
	"syscall"
)

// newProcessGroup has no process groups to make here; the child is
// killed alone.
func newProcessGroup() *syscall.SysProcAttr {
	return nil
}

func killProcessGroup(p *os.Process) {
	if p == nil {
		return
	}
	_ = p.Kill()
}
