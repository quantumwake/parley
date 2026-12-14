//go:build !unix

package plugin

import "testing"

// checkRelayFence does nothing here: the relay is built on unix only.
func checkRelayFence(t *testing.T, public string) { t.Helper() }
