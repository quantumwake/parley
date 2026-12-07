//go:build unix

package plugin

// What a command needs from the relay once the switch is on. Each of the
// first three failed on v0.3.91 (review, 2026-10-13).

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// relayFor serves a session socket in dir whose allowlist sends every
// /api/v1/state/<ns> path to member, as relayAllowFrom does.
func relayFor(t *testing.T, dir, member string) {
	t.Helper()
	sock, ok := relaySocket(dir, "sess")
	if !ok {
		t.Fatal("no socket path")
	}

	ln, err := serveRelay(sock, func(p string) (string, bool) {
		if namespaceOf(p) != "" {
			return member, true
		}
		return "", false
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
}

// The SDK client the relay wraps also talks to the DIRECTORY: /auth/token
// and /auth/ticket. Those are not member paths, so the daemon refuses them,
// and the command gets the relay's 403 instead of falling back.
func TestTheRelayLetsADirectoryRequestGoDirect(t *testing.T) {
	dir := shortDir(t)
	directory := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "directory")
	}))
	defer directory.Close()
	relayFor(t, dir, "https://member.invalid")

	c := directory.Client()
	c.Transport = relayRoundTripper{base: c.Transport, dataDir: dir, session: "sess"}
	resp, err := c.Post(directory.URL+"/auth/token", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "directory" {
		t.Fatalf("a directory request through the relay: status %d body %q", resp.StatusCode, body)
	}
}

// The doorbell's live tail (GET /api/v1/state/<ns>/events) is a stream on
// the same client. Through the relay, a batch the member has flushed must
// reach the command promptly, not when the stream ends.
func TestTheRelayPassesAStreamThroughPromptly(t *testing.T) {
	dir := shortDir(t)
	release := make(chan struct{})
	member := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "batch-1\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer member.Close()
	defer close(release)

	prev := relayClient
	mc := member.Client()
	mc.CheckRedirect = relayClient.CheckRedirect
	relayClient = mc
	t.Cleanup(func() { relayClient = prev })
	relayFor(t, dir, member.URL)

	c := &http.Client{Transport: relayRoundTripper{base: member.Client().Transport, dataDir: dir, session: "sess"}}
	got := make(chan string, 1)
	go func() {
		resp, err := c.Get(member.URL + "/api/v1/state/ns/events?from=0")
		if err != nil {
			got <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		line, _ := bufio.NewReader(resp.Body).ReadString('\n')
		got <- line
	}()

	select {
	case line := <-got:
		if line != "batch-1\n" {
			t.Fatalf("first line through the relay: %q", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a flushed batch did not reach the command within 3s: the relay buffers the stream")
	}
}

// A live tail stays open far longer than a request. The daemon's upstream
// client must not cut a stream at a fixed total timeout.
func TestTheRelayUpstreamHasNoTotalTimeout(t *testing.T) {
	if relayClient.Timeout != 0 {
		t.Fatalf("relayClient.Timeout = %v: every live tail through the relay is cut at that age", relayClient.Timeout)
	}
}

// A member path the daemon will not route (no route for that namespace)
// is answered by the daemon without sending anything upstream, so the
// command connects directly, body and all.
func TestARefusedMemberPathFallsBackToDirect(t *testing.T) {
	dir := shortDir(t)
	got := make(chan string, 1)
	direct := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- r.URL.Path + " " + string(b)
		_, _ = io.WriteString(w, "direct")
	}))
	defer direct.Close()

	sock, _ := relaySocket(dir, "sess")
	ln, err := serveRelay(sock, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	c := direct.Client()
	c.Transport = relayRoundTripper{base: c.Transport, dataDir: dir, session: "sess"}
	resp, err := c.Post(direct.URL+"/api/v1/state/ns/append", "application/json", strings.NewReader(`{"row":1}`))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "direct" {
		t.Fatalf("a refused path: status %d body %q", resp.StatusCode, body)
	}

	if g := <-got; g != `/api/v1/state/ns/append {"row":1}` {
		t.Fatalf("the direct request arrived as %q", g)
	}
}

// Only the daemon's own refusal sends a command direct. A member answer
// carrying the mark is passed through as the member's, so an accepted
// append is not sent twice (a review).
//
// Both answers are tried: a 200 pins the status check, a 403 pins the
// daemon stripping the mark, since each guard alone covers the other.
func TestAMembersHeaderIsNotARefusal(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) { memberMarksItsAnswer(t, status) })
	}
}

func memberMarksItsAnswer(t *testing.T, status int) {
	dir := shortDir(t)
	var appends atomic.Int32
	member := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		appends.Add(1)
		w.Header().Set(relayRefusedHeader, "1")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "ok")
	}))
	defer member.Close()

	prev := relayClient
	mc := member.Client()
	mc.CheckRedirect = relayClient.CheckRedirect
	relayClient = mc
	t.Cleanup(func() { relayClient = prev })
	relayFor(t, dir, member.URL)

	// A client of its own: member.Client() is shared, and rerouting it
	// through the relay would loop the daemon's upstream into itself.
	c := &http.Client{Transport: relayRoundTripper{base: member.Client().Transport, dataDir: dir, session: "sess"}}
	resp, err := c.Post(member.URL+"/api/v1/state/ns/append", "application/json", strings.NewReader(`{"row":1}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if n := appends.Load(); n != 1 {
		t.Fatalf("one append through the relay reached the member %d times", n)
	}
}

// A tail on a quiet channel: the member sends headers at once and no row.
// The command must see the headers promptly, or its header timeout cuts
// every quiet tail.
func TestTheRelayPassesHeadersOfAQuietStream(t *testing.T) {
	dir := shortDir(t)
	release := make(chan struct{})
	member := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer member.Close()
	defer close(release)

	prev := relayClient
	mc := member.Client()
	mc.CheckRedirect = relayClient.CheckRedirect
	relayClient = mc
	t.Cleanup(func() { relayClient = prev })
	relayFor(t, dir, member.URL)

	c := &http.Client{Transport: relayRoundTripper{base: member.Client().Transport, dataDir: dir, session: "sess"}}
	got := make(chan int, 1)
	go func() {
		resp, err := c.Get(member.URL + "/api/v1/state/ns/events?from=0")
		if err != nil {
			got <- -1
			return
		}
		resp.Body.Close()
		got <- resp.StatusCode
	}()

	select {
	case code := <-got:
		if code != http.StatusOK {
			t.Fatalf("a quiet stream through the relay: %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the headers of a quiet stream did not reach the command within 3s")
	}
}

// noDirect fails every request a command would send direct, so an answer
// can only have come through the relay.
type noDirect struct{}

func (noDirect) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("went direct")
}

// The SDK's own request shapes, as the client builds them: reads and
// appends name the namespace with nothing after it. Each must reach the
// member through the relay (real-seat run, 2026-10-14: only /events did).
func TestTheSDKsMemberRequestsGoThroughTheRelay(t *testing.T) {
	dir := shortDir(t)
	got := make(chan string, 1)
	member := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- r.Method + " " + r.URL.RequestURI() + " " + string(b)
		_, _ = io.WriteString(w, "member")
	}))
	defer member.Close()

	prev := relayClient
	mc := member.Client()
	mc.CheckRedirect = relayClient.CheckRedirect
	relayClient = mc
	t.Cleanup(func() { relayClient = prev })
	relayFor(t, dir, member.URL)

	c := &http.Client{Transport: relayRoundTripper{base: noDirect{}, dataDir: dir, session: "sess"}}
	for _, tc := range []struct{ method, uri, body string }{
		{http.MethodGet, "/api/v1/state/ns?offset=0&limit=0", ""},
		{http.MethodPost, "/api/v1/state/ns", `{"row":1}`},
		{http.MethodGet, "/api/v1/state/ns/events?from=0", ""},
	} {
		req, err := http.NewRequest(tc.method, member.URL+tc.uri, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.uri, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != "member" {
			t.Fatalf("%s %s through the relay: status %d body %q", tc.method, tc.uri, resp.StatusCode, body)
		}
		if g, want := <-got, tc.method+" "+tc.uri+" "+tc.body; g != want {
			t.Fatalf("the member saw %q, want %q", g, want)
		}
	}
}

// Only a namespace is a member path: the bare prefix and an empty
// namespace are not.
func TestNamespaceOf(t *testing.T) {
	for path, want := range map[string]string{
		"/api/v1/state/ns":        "ns",
		"/api/v1/state/ns/events": "ns",
		"/api/v1/state/":          "",
		"/api/v1/state//events":   "",
		"/api/v1/state":           "",
		"/auth/token":             "",
	} {
		if got := namespaceOf(path); got != want {
			t.Errorf("namespaceOf(%q) = %q, want %q", path, got, want)
		}
	}
}

// The daemon keeps its connection to the member between requests. Each
// command's request carries Connection: close for its own socket; passed
// upstream, it made every relayed read a new TLS handshake (real-seat run,
// 2026-10-14: 5 reads, 10 connections, slower than direct).
func TestTheRelayReusesItsUpstreamConnection(t *testing.T) {
	dir := shortDir(t)
	var dials atomic.Int32
	member := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Connection") != "" {
			t.Errorf("the member was sent Connection: %q", r.Header.Get("Connection"))
		}
		_, _ = io.WriteString(w, "member")
	}))
	member.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			dials.Add(1)
		}
	}
	member.StartTLS()
	defer member.Close()

	prev := relayClient
	mc := member.Client()
	mc.CheckRedirect = relayClient.CheckRedirect
	relayClient = mc
	t.Cleanup(func() { relayClient = prev })
	relayFor(t, dir, member.URL)

	c := &http.Client{Transport: relayRoundTripper{base: noDirect{}, dataDir: dir, session: "sess"}}
	for i := 0; i < 3; i++ {
		resp, err := c.Get(member.URL + "/api/v1/state/ns?offset=0&limit=0")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	if n := dials.Load(); n != 1 {
		t.Fatalf("three relayed reads opened %d connections to the member, want 1", n)
	}
}

// A header the Connection header names is the connection's too.
func TestHopByHopIncludesWhatConnectionNames(t *testing.T) {
	h := http.Header{"Connection": {"close, X-Private"}}
	for k, want := range map[string]bool{
		"Connection": true, "Keep-Alive": true, "Te": true,
		"x-private": true, "Authorization": false, "Accept": false,
	} {
		if got := hopByHop(k, h); got != want {
			t.Errorf("hopByHop(%q) = %v, want %v", k, got, want)
		}
	}
}
