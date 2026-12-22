// Package profile is one installation parley talks to, kept apart from
// every other one on the same machine.
//
// Before profiles, a machine had one config (~/.statefs-ai/config.json),
// one data directory (~/.statefs-ai) and one pool of identities
// (~/.statefs/identities). Pointing parley at a second installation, say a
// local kind cluster beside statefs.io, meant exporting environment
// variables in the right shell and hoping nothing else read the shared
// files: a session pin could pick a production identity, a shared data
// directory shared subscriptions, and presence went to statefs.ai whatever
// the directory was.
//
// A named profile owns all of that:
//
//	~/.parley/                    PARLEY_HOME
//	  default                     the machine-default profile's name
//	  sessions/<sid>/profile      a session's pin (outside every profile)
//	  profiles/<name>/
//	    profile.json              the schema below, 0600
//	    identities/<id>/identity  this profile's keypairs only (auth keypair)
//	    tokens/                   bearer caches (statefs.ai); oidc.json, the
//	                              sign-in of an auth oidc profile
//	    data/                     spool, subscriptions, cache, logs
//
// The legacy profile is today's layout, unchanged. It is what a machine
// with no ~/.parley/default (and no other pin) gets, so an existing install
// keeps every path and every environment variable it had.
//
// This package is the schema, the layout and the selection ladder. It does
// not know what a gate or a store is; pkg/plugin maps a profile onto the
// running process.
package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/oidcauth"
)

// Legacy is the name of the profile that maps to the pre-profile paths.
// It cannot be created, only selected.
const Legacy = "legacy"

// Version is the profile.json schema version this parley writes.
const Version = 1

// The auth kinds a profile may name.
//
// AuthKeypair is an Ed25519 key enrolled with /auth/enroll and exchanged
// at /auth/token (phase 1). AuthOIDC is a sign-in at an OpenID Connect
// identity provider (`parley login`, pkg/oidcauth): the profile holds no
// key, and every token exchange presents a current id_token that
// `parley auth id-token` answers from the profile's tokens/oidc.json.
const (
	AuthKeypair = "keypair"
	AuthOIDC    = "oidc"
)

// Editions a profile may name. The binary is one build today; the field
// records what the profile expects so a later split can refuse a mismatch.
const (
	EditionOSS       = "oss"
	EditionStatefsAI = "statefs.ai"
)

// Network is the profile's fence (pkg/netfence).
type Network struct {
	Scope      string   `json:"scope"`
	AllowHosts []string `json:"allow_hosts,omitempty"`
}

// Auth is how the profile logs in.
//
// keypair: Identity is a path relative to the profile directory (or
// absolute); empty means identities/default/identity.
//
// oidc: the block is pkg/oidcauth's Config (issuer, client_id, scopes,
// flow, redirect_port), public values only. Identity must be empty: an
// identity known only through the provider holds no key.
type Auth struct {
	Kind     string `json:"kind"`
	Identity string `json:"identity,omitempty"`

	Issuer       string   `json:"issuer,omitempty"`
	ClientID     string   `json:"client_id,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	Flow         string   `json:"flow,omitempty"`
	RedirectPort int      `json:"redirect_port,omitempty"`

	// raw is the block as profile.json spelled it. The typed fields drop
	// what they do not name, and a client_secret dropped silently would be
	// a secret kept on disk with nobody told; oidcauth.ParseConfig reads
	// raw and refuses it.
	raw json.RawMessage
}

// UnmarshalJSON keeps the block as read beside the typed fields.
func (a *Auth) UnmarshalJSON(b []byte) error {
	type plain Auth
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}

	*a = Auth(p)
	a.raw = append(json.RawMessage(nil), b...)
	return nil
}

// hasOIDCFields reports whether any oidc-only field is set.
func (a Auth) hasOIDCFields() bool {
	return a.Issuer != "" || a.ClientID != "" || len(a.Scopes) > 0 || a.Flow != "" || a.RedirectPort != 0
}

// StatefsAI turns statefs.ai integration on for this profile. Absent means
// no request goes to statefs.ai at all. Presence and people default to on
// when the block is present.
type StatefsAI struct {
	API      string `json:"api"`
	Presence *bool  `json:"presence,omitempty"`
	People   *bool  `json:"people,omitempty"`
}

// PresenceOn reports whether presence pings are on.
func (s *StatefsAI) PresenceOn() bool {
	return s != nil && s.API != "" && (s.Presence == nil || *s.Presence)
}

// File is profile.json.
type File struct {
	Version          int             `json:"version"`
	Name             string          `json:"name"`
	Edition          string          `json:"edition,omitempty"`
	Directory        string          `json:"directory"`
	Tenant           string          `json:"tenant,omitempty"`
	Network          Network         `json:"network"`
	Auth             Auth            `json:"auth"`
	StatefsAI        *StatefsAI      `json:"statefs_ai,omitempty"`
	AllowEnvOverride bool            `json:"allow_env_override,omitempty"`
	Features         []string        `json:"features,omitempty"`
	FeaturesOff      []string        `json:"features_off,omitempty"`
	Gates            json.RawMessage `json:"gates,omitempty"`
}

// Policy is the file's network rule as the fence reads it.
func (f File) Policy() (netfence.Policy, error) {
	scope, err := netfence.ParseScope(f.Network.Scope)
	if err != nil {
		return netfence.Policy{}, err
	}

	return netfence.Policy{Scope: scope, AllowHosts: f.Network.AllowHosts}, nil
}

// Validate refuses a file this parley cannot honour exactly. A profile is a
// fence; a field it does not understand must not be silently ignored.
func (f File) Validate() error {
	if f.Version != Version {
		return fmt.Errorf("profile %q: version %d (this parley reads version %d)", f.Name, f.Version, Version)
	}

	if err := ValidName(f.Name); err != nil {
		return err
	}

	if _, err := f.Policy(); err != nil {
		return fmt.Errorf("profile %q: %w", f.Name, err)
	}

	if err := f.validateAuth(); err != nil {
		return err
	}

	switch f.Edition {
	case "", EditionOSS, EditionStatefsAI:
	default:
		return fmt.Errorf("profile %q: edition %q (want %q or %q)", f.Name, f.Edition, EditionOSS, EditionStatefsAI)
	}

	if f.Edition == EditionOSS && f.StatefsAI != nil {
		return fmt.Errorf("profile %q: edition %q cannot enable statefs_ai", f.Name, EditionOSS)
	}

	if f.StatefsAI != nil && f.StatefsAI.API == "" {
		return fmt.Errorf("profile %q: statefs_ai needs an api URL (or remove the block)", f.Name)
	}

	if f.Directory != "" {
		if err := validURL(f.Directory); err != nil {
			return fmt.Errorf("profile %q: directory: %w", f.Name, err)
		}
	}

	return nil
}

// validateAuth checks the auth block for its kind.
func (f File) validateAuth() error {
	switch f.Auth.Kind {
	case "", AuthKeypair:
		if f.Auth.hasOIDCFields() {
			return fmt.Errorf("profile %q: auth issuer, client_id, scopes, flow and redirect_port belong to kind %q, not %q", f.Name, AuthOIDC, AuthKeypair)
		}

		return nil
	case AuthOIDC:
		// The statefs client runs the id-token command through /bin/sh.
		if goos == "windows" {
			return fmt.Errorf("profile %q: auth kind %q is not supported on Windows yet (the statefs client runs `parley auth id-token` through /bin/sh); use auth %q", f.Name, AuthOIDC, AuthKeypair)
		}
	default:
		return fmt.Errorf("profile %q: auth kind %q is not supported by this parley (%q or %q)", f.Name, f.Auth.Kind, AuthKeypair, AuthOIDC)
	}

	if f.Auth.Identity != "" {
		return fmt.Errorf("profile %q: auth kind %q holds no identity file (remove auth.identity); it signs in with `parley login`", f.Name, AuthOIDC)
	}

	// statefs.ai's agent routes sign each request with the identity's key,
	// which an IdP-only identity does not have.
	if f.StatefsAI != nil {
		return fmt.Errorf("profile %q: statefs_ai needs auth kind %q (its agent routes are signed with a key); remove the block for an %q profile", f.Name, AuthKeypair, AuthOIDC)
	}

	if _, err := f.OIDC(); err != nil {
		return fmt.Errorf("profile %q: auth: %w", f.Name, err)
	}

	return nil
}

// goos is runtime.GOOS; a test stands in for another platform.
var goos = runtime.GOOS

// UsesOIDC reports whether the profile signs in at an identity provider.
func (f File) UsesOIDC() bool { return f.Auth.Kind == AuthOIDC }

// OIDC is the profile's sign-in config for pkg/oidcauth. It reads the
// block as profile.json spelled it, so a secret or an unknown field there
// is refused rather than dropped (oidcauth.ParseConfig).
func (f File) OIDC() (oidcauth.Config, error) {
	if !f.UsesOIDC() {
		return oidcauth.Config{}, fmt.Errorf("profile %q: auth kind is %q, not %q", f.Name, f.Auth.Kind, AuthOIDC)
	}

	raw := f.Auth.raw
	if len(raw) == 0 {
		// Built in code (profile create), not read from a file.
		b, err := json.Marshal(f.Auth)
		if err != nil {
			return oidcauth.Config{}, err
		}
		raw = b
	}

	return oidcauth.ParseConfig(raw)
}

func validURL(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return err
	}

	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q is not an http(s) URL", s)
	}

	return nil
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidName refuses a name that could escape the profiles directory or be
// confused with a path.
func ValidName(name string) error {
	if !nameRE.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("profile name %q: lowercase letters, digits, '.', '_' and '-', starting with a letter or digit", name)
	}

	return nil
}

// Home is PARLEY_HOME, else ~/.parley.
func Home() string {
	if h := strings.TrimSpace(os.Getenv("PARLEY_HOME")); h != "" {
		return h
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return ".parley"
	}

	return filepath.Join(home, ".parley")
}

// Paths are where one profile keeps its things.
type Paths struct {
	Root            string // the profile's directory ("" for legacy)
	Config          string // profile.json, or the legacy config.json
	Data            string // spool, subscriptions, cache, logs
	Identities      string // <name>/identity under here
	DefaultIdentity string // the identity used when nothing names one
	TokenRoot       string // bearer caches live in <TokenRoot>/tokens
}

// PathsFor is a named profile's layout. It does not check the profile exists.
func PathsFor(name string) Paths {
	root := filepath.Join(Home(), "profiles", name)
	return Paths{
		Root:            root,
		Config:          filepath.Join(root, "profile.json"),
		Data:            filepath.Join(root, "data"),
		Identities:      filepath.Join(root, "identities"),
		DefaultIdentity: filepath.Join(root, "identities", "default", "identity"),
		TokenRoot:       root,
	}
}

// IdentityPath is the identity file f's auth names, made absolute against
// the profile directory. An oidc profile has none: "".
func (p Paths) IdentityPath(f File) string {
	id := strings.TrimSpace(f.Auth.Identity)
	switch {
	case f.UsesOIDC():
		return ""
	case id == "":
		return p.DefaultIdentity
	case filepath.IsAbs(id):
		return id
	}

	return filepath.Join(p.Root, id)
}

// Relative is path as auth.identity stores it: relative to the profile when
// it lives inside, absolute otherwise.
func (p Paths) Relative(path string) string {
	rel, err := filepath.Rel(p.Root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}

	return rel
}

// Inside reports whether path lies within the profile's directory.
func (p Paths) Inside(path string) bool {
	if p.Root == "" {
		return true
	}

	abs, err := filepath.Abs(path)
	if err != nil {
		return false
	}

	rel, err := filepath.Rel(p.Root, abs)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ErrNotFound is a named profile with no profile.json.
var ErrNotFound = errors.New("no such profile")

// Load reads and validates a named profile.
func Load(name string) (File, Paths, error) {
	if err := ValidName(name); err != nil {
		return File{}, Paths{}, err
	}

	p := PathsFor(name)
	b, err := os.ReadFile(p.Config)
	if os.IsNotExist(err) {
		return File{}, p, fmt.Errorf("%w %q (%s); parley profile create %s --directory URL", ErrNotFound, name, p.Config, name)
	}

	if err != nil {
		return File{}, p, err
	}

	var f File
	if err := json.Unmarshal(b, &f); err != nil {
		return File{}, p, fmt.Errorf("profile %s is not readable JSON: %w", p.Config, err)
	}

	if f.Name == "" {
		f.Name = name
	}

	if f.Name != name {
		return File{}, p, fmt.Errorf("profile %s names itself %q", p.Config, f.Name)
	}

	return f, p, f.Validate()
}

// Save writes f into its profile directory, 0600, atomically. The
// directories it needs are created 0700.
func Save(f File) error {
	if err := f.Validate(); err != nil {
		return err
	}

	p := PathsFor(f.Name)
	for _, d := range []string{p.Root, p.Data, p.Identities, filepath.Join(p.TokenRoot, "tokens")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}

	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}

	return writeAtomic(p.Config, append(b, '\n'), 0o600)
}

// Create writes a new profile and refuses to replace one.
func Create(f File) error {
	if f.Name == Legacy {
		return fmt.Errorf("profile name %q is reserved for the pre-profile layout", Legacy)
	}

	if f.Version == 0 {
		f.Version = Version
	}

	if f.Auth.Kind == "" {
		f.Auth.Kind = AuthKeypair
	}

	if f.Network.Scope == "" {
		f.Network.Scope = string(netfence.Any)
	}

	if err := ValidName(f.Name); err != nil {
		return err
	}

	p := PathsFor(f.Name)
	if _, err := os.Stat(p.Config); err == nil {
		return existsError{f.Name, p.Config}
	}

	if err := f.Validate(); err != nil {
		return err
	}

	for _, d := range []string{p.Root, p.Data, p.Identities, filepath.Join(p.TokenRoot, "tokens")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}

	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}

	// The whole file gets its name in one step, and only when no other
	// command gave that name first: two runs at the same instant make one.
	tmp, err := os.CreateTemp(p.Root, ".profile-*.json")
	if err != nil {
		return err
	}

	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}

	if err := errors.Join(tmp.Chmod(0o600), tmp.Close()); err != nil {
		return err
	}

	if err := os.Link(tmp.Name(), p.Config); errors.Is(err, fs.ErrExist) {
		return existsError{f.Name, p.Config}
	} else if err != nil {
		return err
	}

	return nil
}

// ErrExists is the answer of Create for a profile that is there already.
var ErrExists = errors.New("the profile exists")

type existsError struct{ name, path string }

func (e existsError) Error() string        { return fmt.Sprintf("profile %q exists (%s)", e.name, e.path) }
func (e existsError) Is(target error) bool { return target == ErrExists }

// List is every named profile on this machine, sorted. Legacy is not in it.
func List() []string {
	entries, err := os.ReadDir(filepath.Join(Home(), "profiles"))
	if err != nil {
		return nil
	}

	var out []string
	for _, e := range entries {
		if !e.IsDir() || ValidName(e.Name()) != nil {
			continue
		}

		if _, err := os.Stat(filepath.Join(Home(), "profiles", e.Name(), "profile.json")); err == nil {
			out = append(out, e.Name())
		}
	}

	slices.Sort(out)
	return out
}

// writeAtomic writes through a unique temp file and a rename, so two
// writers never leave a half-written file behind (see plugin.SaveConfig).
func writeAtomic(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}

	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}

	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}
