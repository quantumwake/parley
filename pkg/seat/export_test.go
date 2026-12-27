//go:build unix

package seat

import (
	"testing"
	"time"
)

// ShortenGraces is for a stub, which is quick.
func ShortenGraces(t *testing.T) {
	stop, interrupt, hook, lock := stopGrace, interruptGrace, hookWait, lockWait
	lockWait = 500 * time.Millisecond
	stopGrace, interruptGrace, hookWait = 2*time.Second, time.Second, 5*time.Second
	t.Cleanup(func() { stopGrace, interruptGrace, hookWait, lockWait = stop, interrupt, hook, lock })
}

// Argv is the command line of a start.
func (d Claude) Argv(spec Spec, flag string) []string { return d.argv(spec, flag) }

// HideStarts makes ps say nothing about a guard.
func HideStarts(t *testing.T) {
	bornAt = func(int) string { return "" }
	t.Cleanup(func() { bornAt = startOf })
}
