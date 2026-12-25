//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package seat

import (
	"fmt"
	"os"
	"syscall"
)

// canGuard is false where parley cannot make sure that an agent ends with it.
const canGuard = false

// GuardMain has nothing to hold here: no agent starts.
func GuardMain([]string) int {
	fmt.Fprintln(os.Stderr, "parley: background agents do not run on this system yet")
	return 2
}

func killTree(int) {}

func ownSession() *syscall.SysProcAttr { return nil }
