//go:build unix

package plugin

import (
	"errors"
	"testing"

	"github.com/quantumwake/parley/pkg/netfence"
)

// checkRelayFence: the relay has no Env: it follows the process policy. The
// relay exists on unix only (relay_forward.go), so this check does too.
func checkRelayFence(t *testing.T, public string) {
	t.Helper()
	netfence.Set(netfence.Policy{Scope: netfence.Loopback})
	res, err := relayClient.Get(public)
	if err == nil {
		res.Body.Close()
	}

	if !errors.Is(err, netfence.ErrRefused) {
		t.Errorf("relay: %v", err)
	}
}
