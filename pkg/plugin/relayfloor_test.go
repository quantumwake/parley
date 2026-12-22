//go:build unix

package plugin

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/quantumwake/parley/pkg/clientver"
	adapter "github.com/quantumwake/parley/pkg/store/statefs"
)

// A request that goes through the daemon relay carries this command's
// User-Agent, and a 426 that the daemon passes back is read as too old:
// the relay's transport has the floor wrapper on the outside.
func TestTheRelayIsHeldToTheFloor(t *testing.T) {
	t.Setenv("PARLEY_FEATURES", "daemon-relay")
	floorWorld(t, "0.9.2")
	var agent atomic.Value
	member := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent.Store(r.Header.Get("User-Agent"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write([]byte(`{"error":"client_too_old","client":"parley","min":"0.10.0"}`))
	}))
	t.Cleanup(member.Close)

	prev := relayClient
	mc := member.Client()
	mc.CheckRedirect = relayClient.CheckRedirect
	relayClient = mc
	t.Cleanup(func() { relayClient = prev })
	dir := shortDir(t)
	relayFor(t, dir, member.URL)

	env := Env{Directory: member.URL, DataDir: dir, Session: "sess"}
	st := adapter.New(adapter.Config{Directory: member.URL})
	installRelay(env, st)
	req, _ := http.NewRequest(http.MethodGet, member.URL+"/api/v1/state/ns?offset=0&limit=0", nil)
	res, err := st.Client().HTTP.Do(req)
	if err == nil {
		res.Body.Close()
	}

	if !clientver.IsTooOld(err) {
		t.Fatalf("a 426 through the relay: %v; want too old", err)
	}

	if agent.Load() != "parley/0.9.2" {
		t.Fatalf("the member saw User-Agent %v through the relay", agent.Load())
	}
}
