package statefs

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	sfs "github.com/quantumwake/statefs/client"

	"github.com/quantumwake/parley/pkg/netfence"
)

// TestStoreDialsThroughTheFence: the store's own per-host transport (the
// directory and every member it is routed to) refuses an address outside
// a loopback profile before connecting.
func TestStoreDialsThroughTheFence(t *testing.T) {
	prev := netfence.Current()
	netfence.Set(netfence.Policy{Scope: netfence.Loopback})
	t.Cleanup(func() { netfence.Set(prev) })

	tr := newTransport()
	req, _ := http.NewRequest(http.MethodGet, "http://203.0.113.7:8080/api/v1/state/ns", nil)
	if _, err := tr.RoundTrip(req); !errors.Is(err, netfence.ErrRefused) {
		t.Fatalf("member request: %v, want the fence's refusal", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st := New(Config{Directory: "http://203.0.113.7:8090", Credentials: sfs.Credentials{APIKey: "k"}})
	if _, err := st.Open(ctx, "x", nil); err == nil || !strings.Contains(err.Error(), "netfence") {
		t.Fatalf("Open against a public directory: %v", err)
	}
}
