//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package seat

import (
	"context"
	"errors"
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

func killTree(int, string) {}

func startOf(int) string { return "" }

func lockState(context.Context, string) (*os.File, error) {
	return nil, errors.New("seat: background agents do not run on this system yet")
}

func ownSession() *syscall.SysProcAttr { return nil }
