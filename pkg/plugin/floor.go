package plugin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/clientver"
)

// Version floors, both ways. statefs publishes its release and the oldest
// version of each client it accepts at GET <directory>/api/v1/version;
// parley declares the oldest statefs it supports.
//
// statefs below parley's floor is a warning. parley below the directory's
// floor is a stop: the directory answers 426 to an older parley, so parley
// stops itself first, from the answer cached here, and says how to update
// (pkg/clientver does the stopping; this file feeds it the floor). Hooks
// never fail for it: they tell the agent, and a session's rows stay in its
// spool on this machine until a newer parley sends them.

// MinServer is the oldest statefs parley supports: v0.5.27 carries the
// authenticator verify route that the optional statefs.ai sign-in goes
// through (workflows, personas, presence and joining an identity's
// channels).
const MinServer = "0.5.27"

// MinServerNeed says what stops working below MinServer; it changes with it.
const MinServerNeed = "the authenticator verify route, which the optional statefs.ai sign-in (workflows, personas, presence, channel joins) uses"

// ClientName is parley's key in the directory's min_clients map, and the
// product in its User-Agent.
const ClientName = "parley"

// ClientVersion is this binary's version; main sets it at start.
var ClientVersion string

// UserAgent names parley and its version on outgoing calls, so a server can
// tell which clients are below its floor. Every client that can reach a
// directory sets it (pkg/clientver); this is for a caller that builds its
// own header.
func UserAgent() string { return clientver.UserAgent() }

// The version every request reports is ClientVersion, so a test that sets
// it sets that too.
func init() { clientver.SetVersionSource(func() string { return ClientVersion }) }

// ServerCheckTTL is how long a fetched answer is trusted.
const ServerCheckTTL = time.Hour

// ServerInfo is the directory's answer. Missing means the directory has no
// version route, which is a statefs older than the release that added it.
type ServerInfo struct {
	Version    string            `json:"version"`
	MinClients map[string]string `json:"min_clients"`
	Missing    bool              `json:"missing,omitempty"`
	FetchedMs  int64             `json:"fetched_ms"`
	Directory  string            `json:"directory,omitempty"` // who answered; empty in a cache from before 0.10.0
}

func serverInfoPath(env Env) string { return filepath.Join(env.DataDir, "server.json") }

// KnownServerInfo is the cached answer, without touching the network.
func KnownServerInfo(env Env) (ServerInfo, bool) {
	b, err := os.ReadFile(serverInfoPath(env))
	if err != nil {
		return ServerInfo{}, false
	}

	var s ServerInfo
	if json.Unmarshal(b, &s) != nil {
		return ServerInfo{}, false
	}

	return s, true
}

// CheckServer asks the directory for its version and client floors, caching
// the answer for ServerCheckTTL unless force. An unreachable directory is
// not an answer: the cache stays as it was and ok is false.
func CheckServer(ctx context.Context, env Env, force bool) (ServerInfo, bool) {
	if s, ok := KnownServerInfo(env); ok && !force && time.Since(time.UnixMilli(s.FetchedMs)) < ServerCheckTTL {
		return s, true
	}

	if env.Directory == "" {
		return ServerInfo{}, false
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(env.Directory, "/")+"/api/v1/version", nil)
	if err != nil {
		return ServerInfo{}, false
	}
	req.Header.Set("User-Agent", UserAgent())

	res, err := env.HTTPClient(0).Do(req)
	if err != nil {
		return ServerInfo{}, false
	}
	defer res.Body.Close()

	var s ServerInfo
	switch res.StatusCode {
	case http.StatusOK:
		if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&s) != nil {
			return ServerInfo{}, false
		}
	case http.StatusNotFound:
		s.Missing = true
	default:
		return ServerInfo{}, false
	}

	s.FetchedMs = time.Now().UnixMilli()
	s.Directory = env.Directory
	writeServerInfo(env, s)
	clientver.Register(env.Directory, s.MinClients[ClientName], func(min string) { keepFloor(env, min) })
	return s, true
}

func writeServerInfo(env Env, s ServerInfo) {
	if env.DataDir == "" {
		return
	}

	b, err := json.Marshal(s)
	if err != nil {
		return
	}

	_ = os.MkdirAll(env.DataDir, 0o700)
	_ = os.WriteFile(serverInfoPath(env), b, 0o600)
}

// knownFloor is the oldest parley env's directory accepts, from a cached
// answer that is fresh (ServerCheckTTL) and is that directory's, or "".
// A stale answer stops nothing: the directory's own 426 says it again,
// and that answer is cached.
func knownFloor(env Env) string {
	s, ok := KnownServerInfo(env)
	if !ok || s.Missing || env.Directory == "" || time.Since(time.UnixMilli(s.FetchedMs)) >= ServerCheckTTL {
		return ""
	}

	if s.Directory != "" && clientver.Origin(s.Directory) != clientver.Origin(env.Directory) {
		return ""
	}

	return s.MinClients[ClientName]
}

// noteFloor tells pkg/clientver what is known of env's directory's floor,
// and how to keep the floor a 426 from it names. Every Env that
// EnvFromProcess builds is noted, so every command is held to it.
func noteFloor(env Env) {
	if env.Directory == "" {
		return
	}

	clientver.Register(env.Directory, knownFloor(env), func(min string) { keepFloor(env, min) })
}

// keepFloor caches a floor the directory answered with (a 426), so the
// next process stops before it sends anything.
func keepFloor(env Env, min string) {
	s, ok := KnownServerInfo(env)
	if !ok || (s.Directory != "" && clientver.Origin(s.Directory) != clientver.Origin(env.Directory)) {
		s = ServerInfo{}
	}

	if s.MinClients == nil {
		s.MinClients = map[string]string{}
	}

	s.MinClients[ClientName] = min
	s.Missing = false
	s.FetchedMs = time.Now().UnixMilli()
	s.Directory = env.Directory
	writeServerInfo(env, s)
}

// FloorStop is the error a command gets before it sends anything to env's
// directory, or nil: this parley is below the floor the directory is known
// to have. It reads the cache only, never the network.
func FloorStop(env Env) *clientver.ErrClientTooOld {
	if env.Directory == "" {
		return nil
	}

	noteFloor(env)
	return clientver.StopFor(env.Directory)
}

// tooOldContext is what a hook tells the agent while parley is too old for
// its directory.
func tooOldContext(e *clientver.ErrClientTooOld) string {
	return "parley: this parley is too old for its directory, so it sends nothing there until it is updated; this session's rows stay on this machine meanwhile. Tell the user: " + e.Short()
}

// FloorNotices are the lines to show for s: parley below the server's floor
// for it, or the server below MinServer. A server with no version route
// says nothing either way; anything unparseable never nags.
func FloorNotices(s ServerInfo, current string) []string {
	if s.Missing {
		return nil
	}

	var out []string
	// The server's rule: a floor it ignores is no floor here either.
	if floor := s.MinClients[ClientName]; clientver.Newer(current, floor) {
		out = append(out, "parley "+strings.TrimSpace(current)+" is older than the "+floor+" this statefs requires; update it with `"+clientver.UpgradeCommand+"`, then restart the agent sessions")
	}

	if clientver.Newer(s.Version, MinServer) {
		out = append(out, "statefs "+strings.TrimPrefix(strings.TrimSpace(s.Version), "v")+" is older than the "+MinServer+" parley needs ("+MinServerNeed+"); capture keeps working")
	}

	return out
}
