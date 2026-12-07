package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"sort"
	"strings"
	"sync"
	"time"
)

// demoDomain is the suffix the kind demo's ingress serves.
const demoDomain = "statefs.localhost"

// trap is the forward proxy every parley process is pointed at. It
// resolves the demo's names (forwarding them to the ingress) and refuses,
// and records, everything else.
type trap struct {
	ingress string // 127.0.0.1:<port>
	port    string
	srv     *http.Server
	addr    string
	fwd     *httputil.ReverseProxy

	mu      sync.Mutex
	allowed map[string]int
	streams []*stream // event tails (the doorbell) opened through the trap
	refused []string
}

// stream is one GET .../events through the trap: its status and every
// chunk the member sent, with when it arrived.
type stream struct {
	path   string
	status int
	chunks []chunk
}

// chunk is one read of a stream's body.
type chunk struct {
	at   time.Time
	data string
}

// maxStreamBytes bounds what is kept of one stream.
const maxStreamBytes = 1 << 20

// recorder is a response body that records each chunk as it passes.
type recorder struct {
	io.ReadCloser
	t    *trap
	s    *stream
	kept int
}

func (r *recorder) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 && r.kept < maxStreamBytes {
		r.t.mu.Lock()
		r.s.chunks = append(r.s.chunks, chunk{at: time.Now(), data: string(p[:n])})
		r.t.mu.Unlock()
		r.kept += n
	}

	return n, err
}

// startTrap listens on a loopback port and serves until stop.
func startTrap(port string) (*trap, error) {
	t := &trap{ingress: "127.0.0.1:" + port, port: port, allowed: map[string]int{}}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	t.fwd = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = t.ingress
			pr.Out.Host = pr.In.Host
		},
		// Streams (the doorbell's event tail) must not be buffered.
		FlushInterval: -1,
		ModifyResponse: func(res *http.Response) error {
			if !strings.HasSuffix(res.Request.URL.Path, "/events") {
				return nil
			}

			s := &stream{path: res.Request.URL.Path, status: res.StatusCode}
			t.mu.Lock()
			t.streams = append(t.streams, s)
			t.mu.Unlock()
			res.Body = &recorder{ReadCloser: res.Body, t: t, s: s}
			return nil
		},
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, t.ingress)
			},
			MaxIdleConnsPerHost: 32,
		},
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}

	t.addr = ln.Addr().String()
	t.srv = &http.Server{Handler: t, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = t.srv.Serve(ln) }()
	return t, nil
}

// URL is what HTTP_PROXY is set to.
func (t *trap) URL() string { return "http://" + t.addr }

func (t *trap) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = t.srv.Shutdown(ctx)
}

func (t *trap) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		t.refuse(w, "CONNECT "+r.Host)
		return
	}

	if !r.URL.IsAbs() {
		http.Error(w, "parley-e2e trap: not a proxy request", http.StatusBadRequest)
		return
	}

	if !t.demoHost(r.URL.Host) {
		t.refuse(w, r.Method+" "+r.URL.Scheme+"://"+r.URL.Host)
		return
	}

	t.mu.Lock()
	t.allowed[r.URL.Host]++
	t.mu.Unlock()
	t.fwd.ServeHTTP(w, r)
}

// demoHost is true only for <name>.statefs.localhost on the demo's port.
func (t *trap) demoHost(hostport string) bool {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || port != t.port {
		return false
	}

	return host == demoDomain || strings.HasSuffix(host, "."+demoDomain)
}

func (t *trap) refuse(w http.ResponseWriter, what string) {
	t.mu.Lock()
	t.refused = append(t.refused, what)
	t.mu.Unlock()
	http.Error(w, "parley-e2e trap: egress refused: "+what, http.StatusForbidden)
}

// mark is a point in the refused list, so a scenario can ask what was
// refused since it began.
func (t *trap) mark() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.refused)
}

// refusedSince lists the refusals after m, de-duplicated.
func (t *trap) refusedSince(m int) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, r := range t.refused[m:] {
		if seen[r] {
			continue
		}

		seen[r] = true
		out = append(out, r)
	}

	return out
}

// rang reports the first chunk of a 200 event stream that carried a rows
// frame naming text and arrived between from and to, and how many streams
// were opened and answered 200 in all.
func (t *trap) rang(text string, from, to time.Time) (at time.Time, ok bool, opened, ok200 int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, s := range t.streams {
		opened++
		if s.status != http.StatusOK {
			continue
		}

		ok200++
		for _, c := range s.chunks {
			if c.at.Before(from) || c.at.After(to) || !strings.Contains(c.data, "event: rows") || !strings.Contains(c.data, text) {
				continue
			}

			if !ok || c.at.Before(at) {
				at, ok = c.at, true
			}
		}
	}

	return at, ok, opened, ok200
}

// listenUnix serves the trap on a unix socket as well: how a network
// namespace, which has its own loopback, reaches it.
func (t *trap) listenUnix(path string) error {
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}

	go func() { _ = t.srv.Serve(ln) }()
	return nil
}

// total is every request the trap has seen, forwarded or refused.
func (t *trap) total() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(t.refused)
	for _, c := range t.allowed {
		n += c
	}

	return n
}

// forwarded is how many requests for host the trap has forwarded.
func (t *trap) forwarded(host string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.allowed[host]
}

// allowedHosts lists the demo hosts forwarded so far, with counts.
func (t *trap) allowedHosts() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var hosts []string
	for h, n := range t.allowed {
		hosts = append(hosts, fmt.Sprintf("%s×%d", h, n))
	}

	sort.Strings(hosts)
	return strings.Join(hosts, " ")
}
