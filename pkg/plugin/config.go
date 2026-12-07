package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/quantumwake/parley/pkg/profile"
)

// Config is what `parley enroll` leaves behind so hooks need no
// environment: the directory and the identity file. Environment variables
// still win when set. Lives in ~/.statefs-ai/config.json (per user, per
// host, like the identity).
type Config struct {
	Directory string `json:"directory"`
	Identity  string `json:"identity"`
	Tenant    string `json:"tenant,omitempty"`
	StatefsAI string `json:"statefs_ai,omitempty"` // statefs.ai's API, for a dev or other installation
	Gates     []Gate `json:"gates,omitempty"`      // delivery gates, run last and only on the wait path; none by default
	// Features names the optional paths this machine has turned on, and
	// FeaturesOff the ones it has turned off (features.go). A feature in
	// neither has its own default.
	Features    []string `json:"features,omitempty"`
	FeaturesOff []string `json:"features_off,omitempty"`
}

// DefaultDirectory is empty on purpose: a public plugin must not probe a
// production directory. Enroll writes the directory into the config; the
// environment can still set STATEFS_DIRECTORY.
const DefaultDirectory = ""

// DefaultStatefsAI is empty: statefs.ai is an optional extension, off
// unless STATEFS_AI_APP or the config's statefs_ai (`parley config
// --statefs-ai URL`) names it. A machine that only enrolled sends nothing
// to statefs.ai.
const DefaultStatefsAI = ""

// ConfigPath is the config of the profile this process acts for: a named
// profile's profile.json, or the legacy per-user config, which
// STATEFS_AI_CONFIG overrides (tests point it at a temp file so they never
// touch the real one).
func ConfigPath() string {
	p := CurrentProfile()
	if p.Named() {
		return p.Paths.Config
	}

	return legacyConfigPath()
}

func legacyConfigPath() string {
	if p := os.Getenv("STATEFS_AI_CONFIG"); p != "" {
		return p
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return ".statefs-ai/config.json"
	}

	return filepath.Join(home, ".statefs-ai", "config.json")
}

// LoadConfig reads the config; a missing OR unreadable file is an empty
// config, because a hook must keep working rather than fail a turn over
// one. A caller that is about to WRITE the config must use ReadConfig
// instead: replacing a file it could not read loses whatever was in it.
func LoadConfig() Config {
	c, _ := ReadConfig()
	return c
}

// ReadConfig is LoadConfig, and says whether the file on disk was
// understood. A file that exists and does not parse answers an error, so
// a writer can refuse instead of quietly saving over an enrollment it
// never saw.
func ReadConfig() (Config, error) {
	if p := CurrentProfile(); p.Named() {
		return profileConfig(p)
	}

	var c Config
	b, err := os.ReadFile(legacyConfigPath())
	if err != nil {
		if os.IsNotExist(err) {
			return c, nil // never enrolled: an empty config is the truth
		}

		return c, err
	}

	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, fmt.Errorf("config %s is not readable JSON: %w", legacyConfigPath(), err)
	}

	return c, nil
}

// SaveConfig writes the config with owner-only permissions: into
// profile.json for a named profile, else the legacy config file.
func SaveConfig(c Config) error {
	if p := CurrentProfile(); p.Named() {
		return saveProfileConfig(p, c)
	}

	path := legacyConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}

	// A fixed ".tmp" name is a shared mutable file: two parley processes
	// writing at once truncate each other's and one renames a half-written
	// config, which LoadConfig then reads as an EMPTY config — a machine
	// that looks unenrolled. Several seats share this file on one laptop,
	// so this is a matter of when, not whether. A unique name per writer
	// makes the rename the only shared moment, which is atomic.
	f, err := os.CreateTemp(filepath.Dir(path), ".config-*.json")
	if err != nil {
		return err
	}

	tmp := f.Name()
	defer os.Remove(tmp) // a no-op once the rename below has moved it

	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}

	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}

// profileConfig is a named profile's profile.json seen as a Config. A
// profile that could not be loaded answers its error, so a writer refuses.
func profileConfig(p Profile) (Config, error) {
	if p.Err != nil {
		return Config{}, p.Err
	}

	f := p.File
	c := Config{
		Directory:   strings.TrimRight(f.Directory, "/"),
		Identity:    p.Paths.IdentityPath(f),
		Tenant:      f.Tenant,
		Gates:       decodeGates(f.Gates),
		Features:    f.Features,
		FeaturesOff: f.FeaturesOff,
	}
	if f.StatefsAI != nil {
		c.StatefsAI = strings.TrimRight(f.StatefsAI.API, "/")
	}

	return c, nil
}

// saveProfileConfig writes c back into p's profile.json, keeping every
// field a Config does not carry (network, auth kind, edition, the
// statefs_ai switches). An empty StatefsAI removes the block: no traffic to
// statefs.ai at all.
func saveProfileConfig(p Profile, c Config) error {
	if p.Err != nil {
		return p.Err
	}

	f := p.File
	f.Directory = strings.TrimRight(c.Directory, "/")
	f.Tenant = c.Tenant
	f.Auth.Identity = ""
	if c.Identity != "" && c.Identity != p.Paths.DefaultIdentity && !f.UsesOIDC() {
		f.Auth.Identity = p.Paths.Relative(c.Identity)
	}

	switch ai := strings.TrimRight(c.StatefsAI, "/"); {
	case ai == "":
		f.StatefsAI = nil
	case f.StatefsAI == nil:
		f.StatefsAI = &profile.StatefsAI{API: ai}
	default:
		f.StatefsAI.API = ai
	}

	f.Gates = nil
	if len(c.Gates) > 0 {
		b, err := json.Marshal(c.Gates)
		if err != nil {
			return err
		}
		f.Gates = b
	}

	f.Features, f.FeaturesOff = c.Features, c.FeaturesOff
	return profile.Save(f)
}
