package seat

import (
	"testing"
	"time"
)

// ShortenGraces is for a stub, which is quick.
func ShortenGraces(t *testing.T) {
	stop, interrupt, hook := stopGrace, interruptGrace, hookWait
	stopGrace, interruptGrace, hookWait = 2*time.Second, time.Second, 5*time.Second
	t.Cleanup(func() { stopGrace, interruptGrace, hookWait = stop, interrupt, hook })
}

// Argv is the command line of a start.
func (d Claude) Argv(spec Spec, flag string) []string { return d.argv(spec, flag) }
