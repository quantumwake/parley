package oidcauth

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/quantumwake/parley/pkg/clientver"
)

// The default client says which parley sends each request, as every
// client that can reach a directory does (pkg/clientver).
func TestTheDefaultClientSaysWhichParleySendsIt(t *testing.T) {
	clientver.SetVersion("0.10.0")
	t.Cleanup(func() { clientver.SetVersion("") })
	var agent atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent.Store(r.Header.Get("User-Agent"))
	}))
	defer srv.Close()

	c, err := New(Config{Issuer: srv.URL, ClientID: "parley"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	res, err := c.http.Get(srv.URL + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()

	if agent.Load() != "parley/0.10.0" {
		t.Fatalf("User-Agent %v", agent.Load())
	}
}
