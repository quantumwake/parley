package netfence

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// setPolicy sets the process policy for one test and puts the old one back.
func setPolicy(t *testing.T, p Policy) {
	t.Helper()
	prev := Current()
	Set(p)
	t.Cleanup(func() { Set(prev) })
}

// fakeLookup answers fixed addresses so no test needs DNS.
func fakeLookup(t *testing.T, answers map[string][]string) {
	t.Helper()
	prev := lookup
	lookup = func(_ context.Context, host string) ([]net.IP, error) {
		var out []net.IP
		for _, a := range answers[host] {
			out = append(out, net.ParseIP(a))
		}
		if len(out) == 0 {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return out, nil
	}
	t.Cleanup(func() { lookup = prev })
}

func TestParseScope(t *testing.T) {
	for in, want := range map[string]Scope{"": Any, "any": Any, "LOOPBACK": Loopback, " private ": Private} {
		got, err := ParseScope(in)
		if err != nil || got != want {
			t.Fatalf("ParseScope(%q) = %q, %v; want %q", in, got, err, want)
		}
	}

	if _, err := ParseScope("public"); err == nil {
		t.Fatal("ParseScope(public) should refuse")
	}

	if _, err := ParseScope("closed"); err == nil {
		t.Fatal("closed is internal; a profile must not be able to name it")
	}
}

func TestScopes(t *testing.T) {
	cases := []struct {
		scope Scope
		ip    string
		ok    bool
	}{
		{Loopback, "127.0.0.1", true},
		{Loopback, "::1", true},
		{Loopback, "10.0.0.5", false},
		{Loopback, "203.0.113.7", false},
		{Private, "127.0.0.1", true},
		{Private, "10.0.0.5", true},
		{Private, "192.168.1.2", true},
		{Private, "172.20.0.1", true},
		{Private, "fd00::1", true},
		{Private, "169.254.1.1", true},
		{Private, "203.0.113.7", false},
		{Private, "8.8.8.8", false},
		{Any, "8.8.8.8", true},
		{Closed, "127.0.0.1", false},
	}
	for _, c := range cases {
		if got := (Policy{Scope: c.scope}).AllowsIP(net.ParseIP(c.ip)); got != c.ok {
			t.Errorf("%s allows %s = %v, want %v", c.scope, c.ip, got, c.ok)
		}
	}
}

func TestCheckRefusesAMixedAnswer(t *testing.T) {
	fakeLookup(t, map[string][]string{
		"directory.lan":  {"127.0.0.1", "::1"},
		"split.example":  {"127.0.0.1", "203.0.113.9"},
		"public.example": {"203.0.113.9"},
	})
	p := Policy{Scope: Loopback}
	ctx := context.Background()

	if ips, err := Check(ctx, p, "directory.lan"); err != nil || len(ips) != 2 {
		t.Fatalf("loopback name: %v, %v", ips, err)
	}

	for _, host := range []string{"split.example", "public.example", "203.0.113.9"} {
		_, err := Check(ctx, p, host)
		var r *RefusedError
		if !errors.As(err, &r) || !errors.Is(err, ErrRefused) {
			t.Fatalf("Check(%s) = %v, want a refusal", host, err)
		}
	}
}

func TestAllowHostsPassesWhateverItResolvesTo(t *testing.T) {
	fakeLookup(t, map[string][]string{"api.github.com": {"203.0.113.10"}})
	p := Policy{Scope: Loopback, AllowHosts: []string{"API.GitHub.com"}}
	if _, err := Check(context.Background(), p, "api.github.com"); err != nil {
		t.Fatalf("an allowed host was refused: %v", err)
	}

	if _, err := Check(context.Background(), Policy{Scope: Closed, AllowHosts: []string{"api.github.com"}}, "api.github.com"); err == nil {
		t.Fatal("a closed policy must refuse even an allowed host")
	}
}

// TestLoopbackProfileRefusesAPublicDial is the fence the way a client meets
// it: the dial to a public address fails before any byte is written.
func TestLoopbackProfileRefusesAPublicDial(t *testing.T) {
	setPolicy(t, Policy{Scope: Loopback})
	dialled := false
	dial := Wrap(func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialled = true
		return nil, errors.New("must not be reached")
	})

	_, err := dial(context.Background(), "tcp", "203.0.113.7:443")
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("dial = %v, want a refusal", err)
	}

	if dialled {
		t.Fatal("the underlying dialer ran for a refused address")
	}
}

// TestLoopbackProfileRefusesARedirectToAPublicAddress: a loopback directory
// that answers 307 to a public member cannot send the client there.
func TestLoopbackProfileRefusesARedirectToAPublicAddress(t *testing.T) {
	setPolicy(t, Policy{Scope: Loopback})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://203.0.113.7:8080/api/v1/state/ns", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	c := Client(5 * time.Second)
	res, err := c.Get(srv.URL + "/api/v1/state/ns")
	if err == nil {
		res.Body.Close()
		t.Fatal("the redirect to a public address was followed")
	}

	if !errors.Is(err, ErrRefused) {
		t.Fatalf("err = %v, want the fence's refusal", err)
	}
}

func TestLoopbackProfileReachesALoopbackServer(t *testing.T) {
	setPolicy(t, Policy{Scope: Loopback})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer srv.Close()

	res, err := Client(5 * time.Second).Get(srv.URL)
	if err != nil {
		t.Fatalf("loopback dial refused: %v", err)
	}

	res.Body.Close()
}

func TestOpenPolicyIsUntouched(t *testing.T) {
	setPolicy(t, Policy{})
	var got string
	dial := Wrap(func(_ context.Context, _, addr string) (net.Conn, error) {
		got = addr
		return nil, errors.New("stop")
	})

	_, _ = dial(context.Background(), "tcp", "example.com:443")
	if got != "example.com:443" {
		t.Fatalf("an open policy rewrote the dial to %q", got)
	}
}

// TestAProxyCarriesOnlyWhatTheFenceAllows: behind HTTP(S)_PROXY the dial
// goes to the proxy, so the destination is checked before the proxy is
// chosen. An outside destination never reaches the proxy at all.
func TestAProxyCarriesOnlyWhatTheFenceAllows(t *testing.T) {
	var proxied []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = append(proxied, r.Host)
		_, _ = w.Write([]byte("via proxy"))
	}))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("http_proxy", proxy.URL)
	setPolicy(t, Policy{Scope: Loopback})
	fakeLookup(t, map[string][]string{"directory.example.com": {"203.0.113.20"}})

	// A fresh transport: ProxyFromEnvironment reads the variables once.
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		Proxy: func(r *http.Request) (*url.URL, error) {
			if _, err := Check(r.Context(), Current(), r.URL.Hostname()); err != nil {
				return nil, err
			}
			return url.Parse(proxy.URL)
		},
		DialContext: Wrap((&net.Dialer{Timeout: time.Second}).DialContext),
	}}

	res, err := c.Get("http://directory.statefs.localhost:8494/api/v1/version")
	if err != nil {
		t.Fatalf("a .localhost destination through a loopback proxy: %v", err)
	}
	res.Body.Close()

	_, err = c.Get("https://directory.example.com/api/v1/version")
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("outside destination: %v, want the fence's refusal", err)
	}

	if len(proxied) != 1 || proxied[0] != "directory.statefs.localhost:8494" {
		t.Fatalf("the proxy saw %v; want only the .localhost request", proxied)
	}
}

func TestProxyFuncChecksTheDestination(t *testing.T) {
	setPolicy(t, Policy{Scope: Loopback})
	fakeLookup(t, map[string][]string{"directory.example.com": {"203.0.113.20"}})
	req, _ := http.NewRequest(http.MethodGet, "https://directory.example.com/x", nil)
	if _, err := Proxy(req); !errors.Is(err, ErrRefused) {
		t.Fatalf("Proxy = %v; want the fence's refusal before a proxy is chosen", err)
	}
}

func TestLocalhostSubdomainsAreLoopback(t *testing.T) {
	fakeLookup(t, nil) // the system resolver does not answer them
	ips, err := Check(context.Background(), Policy{Scope: Loopback}, "member-0.statefs.localhost")
	if err != nil || len(ips) != 1 || !ips[0].IsLoopback() {
		t.Fatalf("Check = %v, %v", ips, err)
	}
}

// Names under .localhost (and "localhost.") are dialled at 127.0.0.1
// under every policy but Closed, even when DNS answers a public address
// and even before the open-policy and allow_hosts shortcuts: a profile may
// send plain-http credentials to one.
func TestLoopbackNamesArePinnedUnderEveryPolicy(t *testing.T) {
	fakeLookup(t, map[string][]string{"idp.statefs.localhost": {"203.0.113.7"}, "localhost.": {"203.0.113.7"}})
	for _, p := range []Policy{
		{Scope: Any},
		{Scope: Any, AllowHosts: []string{"idp.statefs.localhost"}},
		{Scope: Private, AllowHosts: []string{"idp.statefs.localhost"}},
		{Scope: Loopback},
	} {
		for _, host := range []string{"idp.statefs.localhost", "IDP.statefs.localhost.", "localhost."} {
			ips, err := Check(context.Background(), p, host)
			if err != nil || len(ips) != 1 || !ips[0].Equal(net.IPv4(127, 0, 0, 1)) {
				t.Fatalf("%v %s: %v, %v; want 127.0.0.1", p, host, ips, err)
			}
		}
	}

	if _, err := Check(context.Background(), Policy{Scope: Closed}, "idp.statefs.localhost"); err == nil {
		t.Fatal("a closed policy reached a loopback name")
	}

	// The open-policy dial goes to the pinned address, not the name.
	var dialed string
	dial := WrapFor(Fixed(Policy{Scope: Any}), func(_ context.Context, _, addr string) (net.Conn, error) {
		dialed = addr
		return nil, errors.New("test: not dialling")
	})
	_, _ = dial(context.Background(), "tcp", "idp.statefs.localhost:8494")
	if dialed != "127.0.0.1:8494" {
		t.Fatalf("open policy dialled %q", dialed)
	}

	_, _ = dial(context.Background(), "tcp", "example.com:443")
	if dialed != "example.com:443" {
		t.Fatalf("open policy rewrote an ordinary name: %q", dialed)
	}
}
