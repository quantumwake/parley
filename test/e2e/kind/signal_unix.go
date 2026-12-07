//go:build !windows

package main

import (
	"os"
	"syscall"
)

// terminate sends SIGTERM to pid; pause and resume stop and continue a
// process (SIGSTOP / SIGCONT). The harness runs on Linux and macOS; the
// Windows file only keeps `GOOS=windows go build ./...` green.
func terminate(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

func pause(p *os.Process) error { return p.Signal(syscall.SIGSTOP) }

func resume(p *os.Process) error { return p.Signal(syscall.SIGCONT) }
