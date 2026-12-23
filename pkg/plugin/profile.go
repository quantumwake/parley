package plugin

// profile.go maps a profile (pkg/profile) onto the running process.
//
// The rule that keeps existing installs unchanged: the zero Profile is the
// legacy profile, and every legacy branch below is the code that ran before
// profiles existed. A named profile is the other branch, and it is strict:
// its files only, its directory only, its network only, and the ambient
// STATEFS_* environment ignored unless the profile allows it. Anything that
// cannot be resolved fails closed (Env.Refused), because falling back to the
// legacy files is exactly the leak profiles exist to stop.
//
// The profile is resolved afresh at each call (a few stat calls): the CLI
// flag, the environment, pins, and the machine default can all change under
// a long-lived process (a wait, the TUI), and its next call should see the
// change the way an identity pin already does.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/procsession"
	"github.com/quantumwake/parley/pkg/profile"
)

// Profile is the profile a process acts for. The zero value is legacy.
type Profile struct {
	Name   string         // "" or profile.Legacy for the pre-profile layout
	Source profile.Source // the ladder rung that chose it
	Pin    string         // the pin file, when a pin chose it
	Paths  profile.Paths  // where its files are (legacy: today's paths)
	File   profile.File   // profile.json (zero for legacy)
	Err    error          // set when the profile could not be used
}

// Named reports whether this process runs under a profile's strict rules
// rather than legacy's. A profile that could not be resolved is strict too:
// a broken pin must never be read as "no profile chosen".
func (p Profile) Named() bool { return p.Err != nil || (p.Name != "" && p.Name != profile.Legacy) }

// Label is the name a person reads: "legacy" for the zero value, and
// "refused:<what>" for a profile that could not be resolved, so it can
// never compare equal to legacy.
func (p Profile) Label() string {
	switch {
	case p.Err != nil && p.Name != "":
		return "refused:" + p.Name
	case p.Err != nil:
		return "refused:" + string(p.Source)
	case !p.Named():
		return profile.Legacy
	}

	return p.Name
}

// ChosenBy says which rung of the profile ladder chose p, with the pin
// file when a pin did: what `parley profile list`, `profile show` and
// `whoami` print, so a person can see why this profile is the one in use.
func (p Profile) ChosenBy() string {
	if p.Pin != "" {
		return string(p.Source) + ": " + p.Pin
	}

	return string(p.Source)
}

// Policy is the fence this profile puts on the process: legacy is open, a
// profile that could not be loaded is closed.
func (p Profile) Policy() netfence.Policy {
	switch {
	case p.Err != nil:
		return netfence.Policy{Scope: netfence.Closed}
	case !p.Named():
		return netfence.Policy{Scope: netfence.Any}
	}

	pol, err := p.File.Policy()
	if err != nil {
		return netfence.Policy{Scope: netfence.Closed}
	}

	return pol
}

// HTTPClient is an http.Client held to env's profile network policy,
// whatever profile the process resolves later (netfence.ClientFor).
func (e Env) HTTPClient(timeout time.Duration) *http.Client {
	return netfence.ClientFor(e.Profile.Policy(), timeout)
}

// sameProfile reports whether an Env built for a is still right for b. A
// refused side is never the same (so the next call re-resolves and sees a
// fixed pin, or keeps refusing), and a named profile whose profile.json
// changed, or was deleted, is not the same profile any more.
func sameProfile(a, b Profile) bool {
	if a.Err != nil || b.Err != nil || a.Label() != b.Label() {
		return false
	}

	return reflect.DeepEqual(a.File, b.File)
}

// profileFlag is --profile, set once by main before anything resolves.
var profileFlag atomic.Pointer[string]

// SetProfileFlag records --profile for this process ("" clears it).
func SetProfileFlag(name string) {
	name = strings.TrimSpace(name)
	profileFlag.Store(&name)
}

// ProfileFlag is --profile as this process recorded it, "" for none. A
// command that acts with another profile for a while puts it back with
// SetProfileFlag.
func ProfileFlag() string {
	if f := profileFlag.Load(); f != nil {
		return *f
	}

	return ""
}

// profileHints are what a hook learned from its stdin: the session and the
// working directory the host named, which beat this process's own.
type profileHints struct{ session, cwd string }

var hints atomic.Pointer[profileHints]

func setProfileHints(session, cwd string) {
	if session == "" && cwd == "" {
		hints.Store(nil)
		return
	}

	hints.Store(&profileHints{session: session, cwd: cwd})
}

// selectProfile walks the ladder for this process.
func selectProfile() (profile.Selection, error) { return selectProfileWith(true) }

// selectProfileWith walks the ladder, with or without this command's
// --profile: without it, it is the profile the session acts for on its
// own (actas.go).
func selectProfileWith(useFlag bool) (profile.Selection, error) {
	in := profile.Inputs{Env: os.Getenv("PARLEY_PROFILE"), Session: SessionFromEnv(), Terminal: startedIn()}
	if f := profileFlag.Load(); f != nil && useFlag {
		in.Flag = *f
	}

	in.CWD, _ = os.Getwd()
	if h := hints.Load(); h != nil {
		if h.session != "" {
			in.Session = h.session
		}
		if h.cwd != "" {
			in.CWD = h.cwd
		}
	}

	return profile.Select(in)
}

// startedIn is where this process may have been started: the terminal session
// of the agent is one of them. Tests replace it.
var startedIn = procsession.Above

// ThisTerminal is the session of the terminal that a person is at. An agent
// that starts there later finds a profile pinned to it. ok is false when
// parley cannot tell. Tests replace it.
var ThisTerminal = procsession.Terminal

// ProfileHere is the profile for an agent that starts now in this terminal and
// this directory. --profile and PARLEY_PROFILE of this command do not count.
func ProfileHere() (profile.Selection, error) {
	in := profile.Inputs{Terminal: startedIn()}
	in.CWD, _ = os.Getwd()
	return profile.Select(in)
}

// ForSession is env for a session learned after the process started (a
// status line reads it from stdin): the session's profile pin now counts,
// for env and for everything this process resolves from here on.
func ForSession(env Env, session string) Env {
	if session == "" {
		return env
	}

	setProfileHints(session, "")
	if p := CurrentProfile(); !sameProfile(p, env.Profile) {
		env = EnvFromProcess()
	}

	env.Session = session
	return env
}

// CurrentProfile is the profile this process acts for right now.
func CurrentProfile() Profile { return profileOf(selectProfile()) }

// profileOf loads the profile a ladder answer names.
func profileOf(sel profile.Selection, err error) Profile {
	p := Profile{Name: sel.Name, Source: sel.Source, Pin: sel.Pin}
	if err != nil {
		p.Err = err
		return p
	}

	if !p.Named() {
		p.Name = profile.Legacy
		p.Paths = legacyPaths()
		return p
	}

	p.File, p.Paths, p.Err = profile.Load(p.Name)
	return p
}

// legacyPaths are today's paths, honouring today's environment variables.
func legacyPaths() profile.Paths {
	home, _ := os.UserHomeDir()
	data := os.Getenv("STATEFS_AI_DATA")
	if data == "" {
		data = home + string(os.PathSeparator) + ".statefs-ai"
	}

	return profile.Paths{
		Config:          legacyConfigPath(),
		Data:            data,
		Identities:      legacyIdentitiesRoot(),
		DefaultIdentity: identityfile.DefaultPath(),
		TokenRoot:       data,
	}
}

// ambientVars are the environment variables a named profile ignores unless
// it sets allow_env_override: each one can point a process at another
// installation (AUTH.md H5). STATEFS_AI_THINKING and STATEFS_AI_REDACT are
// left alone: they change what is recorded, not where it goes.
var ambientVars = []string{
	"STATEFS_DIRECTORY",
	"STATEFS_KEY_FILE",
	"STATEFS_TENANT",
	"STATEFS_ENROLL_URL",
	"STATEFS_AI_APP",
	"STATEFS_AI_CONFIG",
	"STATEFS_AI_DATA",
	"STATEFS_AI_STORE",
}

// profileEnv answers an ambient variable as profile p sees it: always for
// legacy, only with allow_env_override for a named profile, and never
// STATEFS_AI_CONFIG for a named one (profile.json is its config).
func profileEnv(p Profile, key string) string {
	if !p.Named() {
		return os.Getenv(key)
	}

	if !p.File.AllowEnvOverride || key == "STATEFS_AI_CONFIG" {
		return ""
	}

	return os.Getenv(key)
}

// ProfileEnv is an ambient variable as profile p sees it ("" when ignored).
func ProfileEnv(p Profile, key string) string { return profileEnv(p, key) }

// DefaultIdentityPath is the identity file env's profile uses when nothing
// names one: ~/.statefs/identity for legacy, identities/default/identity
// inside a named profile.
func DefaultIdentityPath(env Env) string {
	_, def := identityRoots(env.Profile)
	return def
}

// LegacyDirectory is the directory of the layout from before profiles, "" when
// it has none.
func LegacyDirectory() string {
	if d := strings.TrimSpace(os.Getenv("STATEFS_DIRECTORY")); d != "" {
		return d
	}

	var c Config
	b, err := os.ReadFile(legacyConfigPath())
	if err != nil || json.Unmarshal(b, &c) != nil {
		return ""
	}

	return c.Directory
}

// OffIfEmpty is a statefs.ai URL for display: "off" when there is none.
func OffIfEmpty(s string) string {
	if s == "" {
		return "off"
	}

	return s
}

// IgnoredEnv lists the ambient variables set in this process that p ignores.
func IgnoredEnv(p Profile) []string {
	if !p.Named() {
		return nil
	}

	var out []string
	for _, k := range ambientVars {
		if os.Getenv(k) != "" && profileEnv(p, k) == "" {
			out = append(out, k)
		}
	}

	return out
}

var warned sync.Map // profile name -> struct{}

// warnIgnored says once per process, on stderr, which variables p ignored.
func warnIgnored(p Profile) {
	ignored := IgnoredEnv(p)
	if len(ignored) == 0 {
		return
	}

	if _, dup := warned.LoadOrStore(p.Name, struct{}{}); dup {
		return
	}

	advice := `set "allow_env_override": true in its profile.json to honour them`
	if p.File.AllowEnvOverride {
		advice = "a named profile's config is always its profile.json"
	}

	fmt.Fprintf(os.Stderr, "parley: profile %s ignores %s from the environment (%s)\n", p.Name, strings.Join(ignored, ", "), advice)
}

// envForProfile is EnvFromProcess for a named profile.
func envForProfile(p Profile) Env {
	e := Env{
		Profile:  p,
		Thinking: os.Getenv("STATEFS_AI_THINKING") != "off",
		Session:  SessionFromEnv(),
		DataDir:  p.Paths.Data,
	}
	e.Self, _ = os.Executable()
	netfence.Set(p.Policy())
	if p.Err != nil {
		// Logs go to a sink outside every profile: writing them under
		// profiles/<name>/data would half-create the profile that is
		// missing.
		e.Refused = fmt.Errorf("profile %s: %w", p.Label(), p.Err)
		e.DataDir = filepath.Join(profile.Home(), "refused")
		return e
	}

	warnIgnored(p)
	f := p.File
	e.Directory = strings.TrimRight(f.Directory, "/")
	e.Tenant = f.Tenant
	e.IdentityPath = p.Paths.IdentityPath(f)
	e.TokenRoot = p.Paths.TokenRoot
	e.Features, e.FeaturesOff = f.Features, f.FeaturesOff
	e.Gates = decodeGates(f.Gates)
	if f.StatefsAI != nil {
		e.StatefsAI = strings.TrimRight(f.StatefsAI.API, "/")
		e.Presence = f.StatefsAI.PresenceOn()
	}

	// allow_env_override: the profile asked for today's environment rules.
	// STATEFS_AI_APP may move statefs.ai, never turn it on.
	if v := strings.TrimRight(profileEnv(p, "STATEFS_DIRECTORY"), "/"); v != "" {
		e.Directory = v
	}
	if v := profileEnv(p, "STATEFS_KEY_FILE"); v != "" {
		e.IdentityPath = v
	}
	if v := profileEnv(p, "STATEFS_TENANT"); v != "" {
		e.Tenant = v
	}
	if v := profileEnv(p, "STATEFS_AI_DATA"); v != "" {
		e.DataDir = v
	}
	if v := strings.TrimRight(profileEnv(p, "STATEFS_AI_APP"), "/"); v != "" && e.StatefsAI != "" {
		e.StatefsAI = v
	}
	e.EnrollURL = profileEnv(p, "STATEFS_ENROLL_URL")
	e.FileStore = profileEnv(p, "STATEFS_AI_STORE")
	return e
}

func decodeGates(raw json.RawMessage) []Gate {
	if len(raw) == 0 {
		return nil
	}

	var g []Gate
	_ = json.Unmarshal(raw, &g)
	return g
}

// fileStore is STATEFS_AI_STORE as env's profile sees it.
func fileStore(env Env) string {
	if env.Profile.Named() {
		return env.FileStore
	}

	return os.Getenv("STATEFS_AI_STORE")
}

// keyFileFromEnv reports whether STATEFS_KEY_FILE chose env's identity, in
// which case no pin may move it (today's rule).
func keyFileFromEnv(env Env) bool { return profileEnv(env.Profile, "STATEFS_KEY_FILE") != "" }

// tokenRoot is where bearer caches live: <root>/tokens.
func tokenRoot(env Env) string {
	if env.TokenRoot != "" {
		return env.TokenRoot
	}

	return env.DataDir
}

// childEnviron is the environment for a parley process this one starts (the
// capture daemon, the presence ping): the same, plus the profile, so the
// child acts for the profile this process resolved. Always, legacy
// included: a hook resolves with the session and cwd from its stdin, and a
// child resolving again from its own cwd and environment could land in a
// named profile and upload a legacy session there, or the reverse.
//
// A refused Env starts no child: it answers an error and the caller spawns
// nothing.
func childEnviron(env Env) ([]string, error) {
	if env.Refused != nil {
		return nil, env.Refused
	}

	out := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "PARLEY_PROFILE=") })
	return append(out, "PARLEY_PROFILE="+env.Profile.Label()), nil
}

// ErrIdentityElsewhere is an identity enrolled with another installation
// than the profile's directory.
var ErrIdentityElsewhere = errors.New("identity belongs to another installation")

// IdentityFits refuses an identity a named profile must not act with: one
// whose file records a different directory, or none. Legacy identities
// without the field keep working in the legacy profile, which checks
// nothing. A missing identity file is not this check's business: the caller
// reports "not enrolled" as it always has.
func IdentityFits(env Env) error {
	if env.Refused != nil {
		return env.Refused
	}

	// An oidc profile holds no identity file; the directory checks the
	// id_token's issuer itself.
	if !env.Profile.Named() || UsesOIDC(env) {
		return nil
	}

	f, err := identityfile.Read(env.IdentityPath)
	if err != nil {
		return nil
	}

	if f.Directory == "" {
		return fmt.Errorf("%w: %s records no directory, and profile %s acts only with identities enrolled for %s (parley enroll --profile %s <url>)", ErrIdentityElsewhere, env.IdentityPath, env.Profile.Name, orNone(env.Directory), env.Profile.Name)
	}

	if !SameDirectory(f.Directory, env.Directory) {
		return fmt.Errorf("%w: %s enrolled with %s, profile %s is for %s", ErrIdentityElsewhere, env.IdentityPath, f.Directory, env.Profile.Name, orNone(env.Directory))
	}

	return nil
}

// SameDirectory compares two directory URLs by scheme, host and path,
// ignoring case in the host and a trailing slash.
func SameDirectory(a, b string) bool {
	return normDirectory(a) == normDirectory(b)
}

func normDirectory(s string) string {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return strings.ToLower(s)
	}

	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + strings.TrimRight(u.Path, "/")
}

// EnrollTarget checks an enrollment request against env's profile and
// fills its directory. A named profile enrolls only with its own
// directory: a link from another installation is refused before anything
// is sent. A profile created without a directory takes the link's.
func EnrollTarget(env Env, req enroll.Request) (enroll.Request, error) {
	if env.Refused != nil {
		return req, env.Refused
	}

	if req.Directory == "" {
		req.Directory = env.Directory
	}

	if !env.Profile.Named() || env.Directory == "" || SameDirectory(req.Directory, env.Directory) {
		return req, nil
	}

	return req, fmt.Errorf("%w: the enrollment link is for %s, profile %s is for %s", ErrIdentityElsewhere, req.Directory, env.Profile.Name, env.Directory)
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}

	return s
}
