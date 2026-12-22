// Package clientver names parley on every request it sends, and stops a
// parley that a statefs directory says is too old.
//
// Problem: a statefs directory publishes the oldest parley it accepts
// (min_clients.parley at GET /api/v1/version), but parley only warned
// about it, and most of its requests did not say which parley sent them:
// only the version check and the agent-access client set a User-Agent. So
// a directory could not refuse an old client, and an old client that was
// refused could not tell why.
//
// Decision: one RoundTripper wrapper, used by every client that can reach
// a directory (netfence's clients and the default transport, the statefs
// store, the oidc client, the daemon relay). It
//
//   - sets User-Agent: parley/<version> on a request that has none. A
//     caller that set one on purpose (the GitHub release check sends a
//     generic one) keeps it;
//   - turns a directory's "426 Upgrade Required" with the client_too_old
//     body into ErrClientTooOld, and remembers the floor it names, for this
//     process and (through the saver plugin registers) for the next one;
//   - stops a request to a directory whose known floor is above this
//     version before it is sent, with the same error. The version and
//     health routes are never stopped: they are how a floor is learned.
//
// The floor is kept per directory origin. A client bound to one directory
// (the statefs store: the directory and its members) checks that
// directory's floor for every host it calls; any other client checks the
// floor of the origin it calls, so a request to GitHub or to an identity
// provider is never stopped.
package clientver

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Name is parley's key in a directory's min_clients map, and the product in
// its User-Agent.
const Name = "parley"

// The upgrade steps a person can run by hand. `parley upgrade` runs them.
const (
	InstallScriptURL = "https://raw.githubusercontent.com/quantumwake/parley/main/install.sh"
	InstallCommand   = "curl -fsSL " + InstallScriptURL + " | sh"
	PluginUpdate     = "claude plugin update parley@parley"
	UpgradeCommand   = "parley upgrade"
)

// errorCode is the "error" of a directory's too-old answer.
const errorCode = "client_too_old"

var source atomic.Pointer[func() string]

// SetVersion fixes the version this process reports.
func SetVersion(v string) {
	v = strings.TrimSpace(v)
	SetVersionSource(func() string { return v })
}

// SetVersionSource makes f the version this process reports. plugin points
// it at plugin.ClientVersion, so a test that sets that sets this too.
func SetVersionSource(f func() string) { source.Store(&f) }

// Version is this binary's version, "" when nobody set it.
func Version() string {
	if f := source.Load(); f != nil {
		return strings.TrimSpace((*f)())
	}

	return ""
}

// UserAgent names parley and its version. A process that does not know its
// version says "parley" alone, so a directory never reads it as 0.0.0.
func UserAgent() string {
	if v := Version(); v != "" {
		return Name + "/" + v
	}

	return Name
}

// ErrClientTooOld is a directory refusing this parley, or parley stopping
// itself before it sends a request that directory would refuse.
type ErrClientTooOld struct {
	Version string   // this parley
	Min     string   // the oldest the directory accepts; "" when it did not say
	Upgrade []string // the directory's upgrade commands, if it sent any
	Message string   // the directory's own words, if any
	Local   bool     // stopped here, from the known floor: nothing was sent
}

func (e *ErrClientTooOld) Error() string {
	if e.Min == "" {
		return "parley " + orUnknown(e.Version) + marker + "a newer version"
	}

	return "parley " + orUnknown(e.Version) + marker + e.Min + " or newer"
}

// Steps are the commands that update parley by hand: the directory's when
// it sent some, else the install script and the Claude Code plugin.
// UpgradeCommand is not one: the message gives it on its own line.
func (e *ErrClientTooOld) Steps() []string {
	var steps []string
	for _, s := range e.Upgrade {
		if s = strings.TrimSpace(s); s != "" && s != UpgradeCommand {
			steps = append(steps, s)
		}
	}

	if len(steps) == 0 {
		return []string{InstallCommand, PluginUpdate}
	}

	return steps
}

// Short is the one sentence a hook gives an agent.
func (e *ErrClientTooOld) Short() string {
	return "parley " + orUnknown(e.Version) + " is too old for this directory (needs " + orNewer(e.Min) + "). Run: " + UpgradeCommand
}

func orUnknown(v string) string {
	if v == "" {
		return "(unknown version)"
	}

	return v
}

func orNewer(v string) string {
	if v == "" {
		return "a newer version"
	}

	return v
}

// marker is in every ErrClientTooOld's text: AsTooOld finds one that a
// caller flattened with %v.
const marker = " is too old for this directory; it needs "

// AsTooOld finds an ErrClientTooOld in err's chain. An error that only
// carries its text (a caller wrapped it with %v) answers the one this
// process last saw.
func AsTooOld(err error) (*ErrClientTooOld, bool) {
	if err == nil {
		return nil, false
	}

	var e *ErrClientTooOld
	if errors.As(err, &e) {
		return e, true
	}

	if strings.Contains(err.Error(), marker) {
		if t := Tripped(); t != nil {
			return t, true
		}
	}

	return nil, false
}

// IsTooOld reports whether err is, or carries, ErrClientTooOld.
func IsTooOld(err error) bool {
	_, ok := AsTooOld(err)
	return ok
}

var tripped atomic.Pointer[ErrClientTooOld]

// Tripped is the last ErrClientTooOld this process met, or nil: a 426 from
// a directory, or a request stopped here.
func Tripped() *ErrClientTooOld { return tripped.Load() }

// floor is what this process knows of one directory's floor.
type floor struct {
	cached  string           // from the cache on disk, when it is fresh
	learned string           // from a 426 in this process
	save    func(min string) // keeps a learned floor for the next process
}

var (
	floorsMu sync.Mutex
	floors   = map[string]floor{}
)

// Origin is scheme://host[:port] of u, lower case, or "" when u is not a URL.
func Origin(u string) string {
	p, err := url.Parse(strings.TrimSpace(u))
	if err != nil || p.Host == "" {
		return ""
	}

	return strings.ToLower(p.Scheme + "://" + p.Host)
}

// Register says what the cache knows of directory's floor (min, "" for
// nothing or a stale answer) and how to keep a floor that a 426 teaches
// (save may be nil). A floor learned in this process is kept.
func Register(directory, min string, save func(string)) {
	key := Origin(directory)
	if key == "" {
		return
	}

	floorsMu.Lock()
	defer floorsMu.Unlock()
	f := floors[key]
	f.cached = strings.TrimSpace(min)
	if save != nil {
		f.save = save
	}

	floors[key] = f
}

// Floor is the oldest parley directory is known to accept, "" when nothing
// is known.
func Floor(directory string) string {
	floorsMu.Lock()
	defer floorsMu.Unlock()
	f := floors[Origin(directory)]
	if Newer(f.cached, f.learned) {
		return f.learned
	}

	if f.cached == "" {
		return f.learned
	}

	return f.cached
}

// StopFor is the error a request to directory gets before it is sent, or
// nil when this version is not known to be below its floor. A version or
// floor that does not parse never stops anything.
func StopFor(directory string) *ErrClientTooOld {
	min := Floor(directory)
	if min == "" || !Newer(Version(), min) {
		return nil
	}

	return &ErrClientTooOld{Version: Version(), Min: min, Local: true}
}

// learn keeps a floor a directory answered with.
func learn(directory string, e *ErrClientTooOld) {
	tripped.Store(e)
	key := Origin(directory)
	if key == "" || e.Min == "" {
		return
	}

	floorsMu.Lock()
	f := floors[key]
	f.learned = e.Min
	floors[key] = f
	save := f.save
	floorsMu.Unlock()
	if save != nil {
		save(e.Min)
	}
}

// Reset forgets every floor and the tripped error. For tests.
func Reset() {
	floorsMu.Lock()
	floors = map[string]floor{}
	floorsMu.Unlock()
	tripped.Store(nil)
}

// Transport is the wrapper. Directory, when set, is the directory whose
// floor every request is held to, whatever host it goes to.
type Transport struct {
	Base      http.RoundTripper
	Directory string
}

// Wrap is rt behind the wrapper, held to the floor of each request's own
// origin. A wrapper is not wrapped twice.
func Wrap(rt http.RoundTripper) http.RoundTripper { return WrapFor("", rt) }

// WrapFor is rt behind the wrapper, held to directory's floor.
func WrapFor(directory string, rt http.RoundTripper) http.RoundTripper {
	if t, ok := rt.(*Transport); ok && t.Directory == directory {
		return t
	}

	return &Transport{Base: rt, Directory: directory}
}

// Unwrap is the transport under the wrapper.
func (t *Transport) Unwrap() http.RoundTripper { return t.base() }

func (t *Transport) base() http.RoundTripper {
	if t.Base != nil {
		return t.Base
	}

	return http.DefaultTransport
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	directory := t.Directory
	if directory == "" {
		directory = req.URL.Scheme + "://" + req.URL.Host
	}

	if !openRoute(req.URL.Path) {
		if e := StopFor(directory); e != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}

			tripped.Store(e)
			return nil, e
		}
	}

	if _, set := req.Header["User-Agent"]; !set {
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", UserAgent())
	}

	res, err := t.base().RoundTrip(req)
	if err != nil {
		return nil, err
	}

	e, res := tooOld(res)
	if e == nil {
		return res, nil
	}

	_ = res.Body.Close()
	learn(directory, e)
	return nil, e
}

// openRoute is a route no floor closes: the version route (how the floor
// is learned) and the health checks.
func openRoute(path string) bool {
	path = strings.TrimRight(path, "/")
	for _, r := range []string{"/api/v1/version", "/health", "/healthz", "/readyz", "/livez", "/api/v1/health"} {
		if strings.HasSuffix(path, r) {
			return true
		}
	}

	return false
}

// tooOldBody is the directory's too-old answer.
type tooOldBody struct {
	Error   string   `json:"error"`
	Client  string   `json:"client"`
	Version string   `json:"version"`
	Min     string   `json:"min"`
	Message string   `json:"message"`
	Upgrade []string `json:"upgrade"`
}

// bodyPeek is how much of an error body is read to look for client_too_old.
const bodyPeek = 64 << 10

// tooOld reads res for a too-old answer: a 426, or any 4xx whose JSON body
// says client_too_old. A response that is not one goes back with its body
// whole. A 426 that asks for a protocol upgrade (an Upgrade header and no
// client_too_old body) is not one either.
func tooOld(res *http.Response) (*ErrClientTooOld, *http.Response) {
	if res.StatusCode < 400 || res.StatusCode > 499 {
		return nil, res
	}

	if res.StatusCode != http.StatusUpgradeRequired && !jsonBody(res) {
		return nil, res
	}

	head, err := io.ReadAll(io.LimitReader(res.Body, bodyPeek))
	res.Body = restored{Reader: io.MultiReader(bytes.NewReader(head), res.Body), Closer: res.Body}
	var b tooOldBody
	isOurs := err == nil && json.Unmarshal(head, &b) == nil && b.Error == errorCode
	switch {
	case isOurs:
	case res.StatusCode == http.StatusUpgradeRequired && res.Header.Get("Upgrade") == "":
		b = tooOldBody{}
	default:
		return nil, res
	}

	v := strings.TrimSpace(b.Version)
	if v == "" {
		v = Version()
	}

	return &ErrClientTooOld{Version: v, Min: strings.TrimSpace(b.Min), Upgrade: b.Upgrade, Message: strings.TrimSpace(b.Message)}, res
}

func jsonBody(res *http.Response) bool {
	mt, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	return err == nil && (mt == "application/json" || strings.HasSuffix(mt, "+json"))
}

// restored is a body that was partly read, put back together.
type restored struct {
	io.Reader
	io.Closer
}

// Newer answers whether b is a higher version than a. Both are dotted
// numbers with an optional "v"; anything that does not parse compares as
// not newer, so a malformed answer never stops anything.
func Newer(a, b string) bool {
	pa, pb := parse(a), parse(b)
	if pa == nil || pb == nil {
		return false
	}

	for i := range 3 {
		if pb[i] != pa[i] {
			return pb[i] > pa[i]
		}
	}

	return false
}

func parse(v string) []int {
	parts := strings.SplitN(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".", 4)
	if len(parts) < 3 {
		return nil
	}

	out := make([]int, 3)
	for i := range 3 {
		p := parts[i]
		if i == 2 {
			// "3-rc.1" and "3+build" are patch 3.
			if j := strings.IndexAny(p, "-+"); j >= 0 {
				p = p[:j]
			}
		}

		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return nil
		}

		out[i] = n
	}

	return out
}
