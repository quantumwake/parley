//go:build windows

package main

import (
	"errors"
	"os"
)

// The kind harness does not run on Windows; these exist so the module
// builds there (see signal_unix.go).
var errNoSignals = errors.New("the kind harness needs Unix signals")

func terminate(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}

	return p.Kill()
}

func pause(*os.Process) error { return errNoSignals }

func resume(*os.Process) error { return errNoSignals }
