package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/profile"
)

// orgPinEnv is a named profile of the auth kind given, in tenant acme, and the
// pin file of session s with text.
func orgPinEnv(t *testing.T, kind, text string) Env {
	t.Helper()
	env := Env{DataDir: t.TempDir(), Tenant: "acme", Profile: Profile{Name: "p", File: profile.File{Name: "p", Tenant: "acme", Auth: profile.Auth{Kind: kind}}}}
	path := sessionOrgPath(env, "s")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	return env
}

func TestTheSessionPinOfAnOrganization(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("PARLEY_SESSION", "")
	t.Setenv("STATEFS_TENANT", "")
	if e, by := orgPinEnv(t, profile.AuthOIDC, "globex\n").ActingPin("s", ""); e.Tenant != "globex" || by != PinnedBySessionOrg {
		t.Errorf("a sign-in: %s %q", e.Tenant, by)
	}

	// A profile with a key acts in the tenant of its key.
	if e, by := orgPinEnv(t, profile.AuthKeypair, "globex\n").ActingPin("s", ""); e.Tenant != "acme" || by != "" {
		t.Errorf("a key: %s %q", e.Tenant, by)
	}

	if e, by := orgPinEnv(t, profile.AuthKeypair, "globex\n").WithSessionOrg("s"); e.Tenant != "acme" || by != "" {
		t.Errorf("a key, the pin itself: %s %q", e.Tenant, by)
	}

	// A text that is not the name of an organization is not used, and said.
	env := orgPinEnv(t, profile.AuthOIDC, "glo bex/../x\n")
	env.Session = "s"
	if e, by := env.ActingPin("s", ""); e.Tenant != "acme" || by != "" || SessionOrgIgnored(env) == "" {
		t.Errorf("a wrong text: %s %q %q", e.Tenant, by, SessionOrgIgnored(env))
	}

	if SessionOrgIgnored(orgPinEnv(t, profile.AuthOIDC, "globex")) != "" {
		t.Error("a good pin is said to be ignored")
	}

	// STATEFS_TENANT of a profile that permits it wins over the pin.
	env = orgPinEnv(t, profile.AuthOIDC, "globex")
	env.Profile.File.AllowEnvOverride = true
	t.Setenv("STATEFS_TENANT", "initech")
	if e, by := env.ActingPin("s", ""); e.Tenant == "globex" || by != "" {
		t.Errorf("STATEFS_TENANT: %s %q", e.Tenant, by)
	}

	t.Setenv("STATEFS_TENANT", "")
	for _, id := range []string{"..", "../x", `a\b`, "."} {
		if err := PinSessionOrg(orgPinEnv(t, profile.AuthOIDC, "acme"), id, "globex"); err == nil || !strings.Contains(err.Error(), "is not a session id") {
			t.Errorf("session id %q: %v", id, err)
		}

		if err := PinSessionIdentity(orgPinEnv(t, profile.AuthKeypair, ""), id, "default"); err == nil || !strings.Contains(err.Error(), "is not a session id") {
			t.Errorf("identity, session id %q: %v", id, err)
		}
	}
}
