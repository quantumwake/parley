// Package netfence decides which hosts this parley process may connect to.
//
// A profile names the installation it talks to, and its network scope says
// where that installation can be: on this machine (loopback), on a private
// network (private), or anywhere (any). The fence turns that into one check
// at the only moment that matters, the dial. Every outbound client in parley
// dials through Wrap: the statefs SDK and the member URLs the directory hands
// out, enroll, the version floor, statefs.ai, and the daemon's relay. A
// redirect is a new dial, so a 307 to a public ingress is refused as well.
//
// Why at the dial and not at the URL: a URL check misses redirects, member
// routes and hostnames that resolve somewhere unexpected. The dial sees the
// address the bytes would go to. The host is resolved here, every address it
// resolves to must be inside the scope, and the connection is made to the
// address that was checked, so a second lookup cannot answer differently.
//
// The policy is process-wide because a parley process acts for one profile
// at a time; the profile resolution in pkg/plugin sets it. The zero policy is
// Any, which is exactly what parley did before profiles existed, so a process
// that never sets one behaves as it always has.
package netfence

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quantumwake/parley/pkg/clientver"
)

// Scope is how far a profile's traffic may go.
type Scope string

const (
	// Loopback allows only this machine: 127.0.0.0/8 and ::1.
	Loopback Scope = "loopback"
	// Private allows loopback, RFC 1918, unique-local IPv6 and link-local.
	Private Scope = "private"
	// Any allows every address. It is the legacy behaviour.
	Any Scope = "any"
	// Closed allows nothing. It is what a process gets when its profile
	// could not be loaded: failing closed is the only safe answer when we
	// do not know which installation we are meant to talk to.
	Closed Scope = "closed"
)

// ParseScope accepts the profile spellings. "" is Any.
func ParseScope(s string) (Scope, error) {
	switch Scope(strings.ToLower(strings.TrimSpace(s))) {
	case "", Any:
		return Any, nil
	case Loopback:
		return Loopback, nil
	case Private:
		return Private, nil
	}

	return "", fmt.Errorf("network scope %q: want loopback, private or any", s)
}

// Policy is one profile's network rule: the scope, plus exact host names
// that are allowed whatever they resolve to.
type Policy struct {
	Scope      Scope
	AllowHosts []string
}

// String is the policy as a person reads it.
func (p Policy) String() string {
	s := string(p.scope())
	if len(p.AllowHosts) > 0 {
		s += " + " + strings.Join(p.AllowHosts, ",")
	}

	return s
}

func (p Policy) scope() Scope {
	if p.Scope == "" {
		return Any
	}

	return p.Scope
}

// Open reports whether the policy lets everything through.
func (p Policy) Open() bool { return p.scope() == Any }

// AllowsHost reports whether host is named in AllowHosts (case-insensitive,
// exact). A Closed policy allows no host.
func (p Policy) AllowsHost(host string) bool {
	if p.scope() == Closed {
		return false
	}

	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return slices.ContainsFunc(p.AllowHosts, func(h string) bool {
		return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".") == host
	})
}

// AllowsIP reports whether ip is inside the scope.
func (p Policy) AllowsIP(ip net.IP) bool {
	switch p.scope() {
	case Any:
		return true
	case Loopback:
		return ip.IsLoopback()
	case Private:
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}

	return false
}

// RefusedError is a dial the fence stopped. Nothing was sent.
type RefusedError struct {
	Host   string
	IP     net.IP // nil when the host was refused before resolving
	Policy Policy
}

func (e *RefusedError) Error() string {
	if e.IP == nil {
		return fmt.Sprintf("netfence: %s is outside this profile's network (%s)", e.Host, e.Policy)
	}

	return fmt.Sprintf("netfence: %s (%s) is outside this profile's network (%s)", e.Host, e.IP, e.Policy)
}

// ErrRefused matches every RefusedError with errors.Is.
var ErrRefused = errors.New("netfence: refused")

// Is lets errors.Is(err, ErrRefused) match.
func (e *RefusedError) Is(target error) bool { return target == ErrRefused }

var current atomic.Pointer[Policy]

// Set makes p the process's policy. Dials already in flight finish under
// the policy they started with.
func Set(p Policy) {
	p.AllowHosts = slices.Clone(p.AllowHosts)
	current.Store(&p)
}

// Current is the process's policy; Any until Set is called.
func Current() Policy {
	if p := current.Load(); p != nil {
		return *p
	}

	return Policy{Scope: Any}
}

// DialFunc is the shape of net.Dialer.DialContext.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// lookup resolves a host. Tests replace it so no test needs DNS.
var lookup = func(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}

	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}

	return ips, nil
}

// Check answers the addresses host may be dialled at under p, or the
// refusal. An allowed host name is answered nil, nil: dial it as named.
//
// A loopback name (PinnedLoopback) is answered 127.0.0.1 under every
// policy but Closed, before the open-policy and allow_hosts shortcuts:
// RFC 6761 makes those names loopback by definition, the system resolver
// often does not answer them (macOS sends them to DNS), and a profile may
// send plain-http credentials to one (the kind demo's identity provider).
// Whatever a DNS server says, they are dialled at loopback.
func Check(ctx context.Context, p Policy, host string) ([]net.IP, error) {
	if PinnedLoopback(host) {
		if p.scope() == Closed {
			return nil, &RefusedError{Host: host, Policy: p}
		}

		return []net.IP{net.IPv4(127, 0, 0, 1)}, nil
	}

	if p.Open() || p.AllowsHost(host) {
		return nil, nil
	}

	if p.scope() == Closed {
		return nil, &RefusedError{Host: host, Policy: p}
	}

	ips := []net.IP{net.ParseIP(strings.Trim(host, "[]"))}
	if ips[0] == nil {
		var err error
		if ips, err = lookup(ctx, host); err != nil {
			return nil, err
		}
	}

	if len(ips) == 0 {
		return nil, fmt.Errorf("netfence: %s resolved to no address", host)
	}

	// Every address must be inside: a name that resolves to one private and
	// one public address is a name that can reach the public one.
	for _, ip := range ips {
		if !p.AllowsIP(ip) {
			return nil, &RefusedError{Host: host, IP: ip, Policy: p}
		}
	}

	return ips, nil
}

// PinnedLoopback reports whether host is a name the fence always dials at
// 127.0.0.1: a subdomain of .localhost, or "localhost." (the trailing dot
// skips /etc/hosts and asks DNS). Plain "localhost" is left to the hosts
// file, which always answers it.
func PinnedLoopback(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "localhost." || strings.HasSuffix(strings.TrimSuffix(h, "."), ".localhost")
}

// Source answers the policy a dial is held to. Current is the process's
// policy; Fixed pins one, which is what a client built for one profile's
// Env uses, so a long-lived process that later resolves another profile
// cannot move the fence under a client it already built.
type Source func() Policy

// Fixed is a Source that always answers p.
func Fixed(p Policy) Source {
	p.AllowHosts = slices.Clone(p.AllowHosts)
	return func() Policy { return p }
}

// Wrap puts the process policy (Current, read at each dial) in front of
// dial. Clients built for an Env use WrapFor with that Env's policy.
func Wrap(dial DialFunc) DialFunc { return WrapFor(Current, dial) }

// WrapFor puts the policy src answers in front of dial.
func WrapFor(src Source, dial DialFunc) DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		p := src()
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}

		if p.Open() && !PinnedLoopback(host) {
			return dial(ctx, network, addr)
		}

		ips, err := Check(ctx, p, host)
		if err != nil {
			return nil, err
		}

		if ips == nil {
			return dial(ctx, network, addr)
		}

		// Dial the addresses that were checked, not the name: a second
		// lookup inside the dialer could answer differently.
		var last error
		for _, ip := range ips {
			c, err := dial(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return c, nil
			}

			last = err
		}

		return nil, last
	}
}

// Proxy is ProxyFor(Current).
func Proxy(req *http.Request) (*url.URL, error) { return ProxyFor(Current)(req) }

// ProxyFor is http.ProxyFromEnvironment, with the fence in front of it.
//
// Through a proxy the dial goes to the proxy, not to the destination, so
// the dial check alone would only vet the proxy. A fenced profile
// therefore checks the destination here, before the proxy is chosen: a
// destination outside the scope fails the request and nothing is sent. The
// proxy's own address is then dialled through the fence like any other, so
// it must be inside the scope too. What remains is a proxy that resolves a
// name differently from this machine; a profile that cannot accept that
// runs without HTTP(S)_PROXY.
func ProxyFor(src Source) func(*http.Request) (*url.URL, error) {
	return func(req *http.Request) (*url.URL, error) {
		p := src()
		if p.Open() {
			return http.ProxyFromEnvironment(req)
		}

		if _, err := Check(req.Context(), p, req.URL.Hostname()); err != nil {
			return nil, err
		}

		return http.ProxyFromEnvironment(req)
	}
}

func newTransport(src Source) *http.Transport {
	t := baseTransport.Clone()
	t.Proxy = ProxyFor(src)
	t.DialContext = WrapFor(src, (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext)
	return t
}

var (
	// Go's defaults, taken before main installs the fenced transport as
	// http.DefaultTransport.
	baseTransport = http.DefaultTransport.(*http.Transport).Clone()
	sharedOnce    sync.Once
	shared        *http.Transport
	pinned        sync.Map // policy key -> *http.Transport
)

// Transport is the shared transport on the process policy, for clients
// with no Env to hand (the daemon relay; http.DefaultTransport in main).
func Transport() *http.Transport {
	sharedOnce.Do(func() { shared = newTransport(Current) })
	return shared
}

// TransportFor is the shared transport for one policy. Transports are
// kept per policy, so clients for the same profile share connections.
func TransportFor(p Policy) *http.Transport {
	key := string(p.scope()) + "\x00" + strings.Join(p.AllowHosts, "\x00")
	if t, ok := pinned.Load(key); ok {
		return t.(*http.Transport)
	}

	t, _ := pinned.LoadOrStore(key, newTransport(Fixed(p)))
	return t.(*http.Transport)
}

// Client is an http.Client on the process-policy transport with a total
// timeout (0 = none). Its requests say which parley sends them, and stop
// when the directory is known to refuse this version (pkg/clientver).
func Client(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: clientver.Wrap(Transport())}
}

// ClientFor is an http.Client held to p whatever the process policy is,
// behind the same wrapper as Client.
func ClientFor(p Policy, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: clientver.Wrap(TransportFor(p))}
}
