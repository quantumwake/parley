package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/quantumwake/parley/pkg/clientver"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/scope"
)

// TestMain points the default directory at a closed loopback port, so a
// test that forgets --directory fails fast instead of asking the real
// statefs.io (TestProfileCreateOIDC did, once a missing --issuer became
// a lookup, and failed when production began listing its provider).
//
// The release check gets the same treatment: no test asks GitHub, and no
// test starts the detached `upgrade-check` (it would run this test binary).
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "stub-claude" { // bgrun_test.go
		stubClaude(os.Args[2:])
		os.Exit(0)
	}

	defaultDirectory = "http://127.0.0.1:1"
	plugin.ReleaseAPI = "http://127.0.0.1:1/repos/quantumwake/parley/releases/latest"
	plugin.UpgradeSpawn = func(plugin.Env) error { return nil }
	// No test reads this machine's ~/.parley/scope (ui_test.go asks for
	// the real answer where it needs one).
	plugin.ScopeAt = alwaysOn
	profile.SkipThisCheckout()
	// Tests run as a terminal, whatever agent host runs `go test`: the
	// agent session gate reads these (pkg/plugin/actas.go).
	for _, k := range []string{"CLAUDE_CODE_SESSION_ID", "CLAUDECODE", "GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "KAS_SESSION_ID", "ANTIGRAVITY_SOURCE_METADATA"} {
		_ = os.Unsetenv(k)
	}
	os.Exit(m.Run())
}

// providersDirectory is a directory answering GET /auth/providers with
// body (status 200) or status alone, counting the calls.
func providersDirectory(t *testing.T, status int, body string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/auth/providers" {
			http.NotFound(w, r)
			return
		}

		hits.Add(1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	return ts, &hits
}

// isolatedProfiles points the profile store at a temp HOME.
func isolatedProfiles(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PARLEY_HOME", filepath.Join(home, "parley-home"))
	for _, k := range []string{"STATEFS_DIRECTORY", "STATEFS_KEY_FILE", "STATEFS_TENANT", "STATEFS_AI_CONFIG", "STATEFS_AI_DATA", "STATEFS_AI_APP", "PARLEY_PROFILE"} {
		t.Setenv(k, "")
	}

	prev := netfence.Current()
	t.Cleanup(func() { netfence.Set(prev) })
}

const oneProvider = `{"providers":[{"issuer":"https://idp.example","client_id":"client_1","label":"Sign in","scope":"openid profile email offline_access"}]}`

// --auth oidc with only a directory: issuer, client, scopes and the
// device flow come from the directory's list.
func TestProfileCreateFillsOIDCFromTheDirectory(t *testing.T) {
	isolatedProfiles(t)
	dir, hits := providersDirectory(t, http.StatusOK, oneProvider)

	if err := cmdProfile([]string{"create", "hosted", "--auth", "oidc", "--directory", dir.URL}); err != nil {
		t.Fatal(err)
	}

	f, _, err := profile.Load("hosted")
	if err != nil {
		t.Fatal(err)
	}

	a := f.Auth
	if hits.Load() != 1 || f.Directory != dir.URL || a.Issuer != "https://idp.example" || a.ClientID != "client_1" ||
		a.Flow != "device" || strings.Join(a.Scopes, ",") != "profile,email,offline_access" {
		t.Fatalf("hits %d, profile %+v", hits.Load(), f)
	}
}

// An explicit --scopes or --flow survives the fill.
func TestProfileCreateKeepsExplicitOIDCFlags(t *testing.T) {
	isolatedProfiles(t)
	dir, _ := providersDirectory(t, http.StatusOK, oneProvider)

	if err := cmdProfile([]string{"create", "hosted", "--auth", "oidc", "--directory", dir.URL,
		"--scopes", "offline_access", "--flow", "pkce_loopback"}); err != nil {
		t.Fatal(err)
	}

	f, _, err := profile.Load("hosted")
	if err != nil || f.Auth.Flow != "pkce_loopback" || strings.Join(f.Auth.Scopes, ",") != "offline_access" {
		t.Fatalf("profile %+v, %v", f, err)
	}
}

// --issuer and --client-id together skip the fetch entirely, and an
// oidc profile with no --directory gets the hosted directory.
func TestProfileCreateOIDCDefaultsAndExplicitFlags(t *testing.T) {
	isolatedProfiles(t)

	if err := cmdProfile([]string{"create", "hosted", "--auth", "oidc", "--issuer", "https://idp.example", "--client-id", "c"}); err != nil {
		t.Fatal(err)
	}

	f, _, err := profile.Load("hosted")
	if err != nil || f.Directory != "http://127.0.0.1:1" || f.Auth.Flow != "" || f.Auth.ClientID != "c" {
		t.Fatalf("profile %+v, %v", f, err)
	}

	// A keypair profile keeps an empty directory for enroll to fill.
	if err := cmdProfile([]string{"create", "kp", "--auth", "keypair"}); err != nil {
		t.Fatal(err)
	}

	if f, _, err := profile.Load("kp"); err != nil || f.Directory != "" {
		t.Fatalf("keypair profile %+v, %v", f, err)
	}
}

// Several providers need --issuer to choose; --issuer alone picks that
// provider's client.
func TestProfileCreateChoosesAmongProviders(t *testing.T) {
	isolatedProfiles(t)
	two := `{"providers":[{"issuer":"https://a.example","client_id":"ca","scope":"openid"},{"issuer":"https://b.example/","client_id":"cb","scope":"openid offline_access"}]}`
	dir, _ := providersDirectory(t, http.StatusOK, two)

	err := cmdProfile([]string{"create", "x", "--auth", "oidc", "--directory", dir.URL})
	if err == nil || !strings.Contains(err.Error(), "--issuer") || !strings.Contains(err.Error(), "https://a.example") {
		t.Fatalf("several providers: %v", err)
	}

	if err := cmdProfile([]string{"create", "x", "--auth", "oidc", "--directory", dir.URL, "--issuer", "https://b.example"}); err != nil {
		t.Fatal(err)
	}

	f, _, err := profile.Load("x")
	if err != nil || f.Auth.ClientID != "cb" || strings.Join(f.Auth.Scopes, ",") != "offline_access" {
		t.Fatalf("profile %+v, %v", f, err)
	}

	if err := cmdProfile([]string{"create", "w", "--auth", "oidc", "--directory", dir.URL, "--issuer", "https://a.example", "--client-id", "mine"}); err != nil {
		t.Fatal(err)
	}

	if err := cmdProfile([]string{"create", "v", "--auth", "oidc", "--directory", dir.URL, "--client-id", "mine", "--issuer", "https://b.example/"}); err != nil {
		t.Fatal(err)
	}

	if f, _, err := profile.Load("v"); err != nil || f.Auth.ClientID != "mine" || f.Auth.Issuer != "https://b.example/" {
		t.Fatalf("an explicit --client-id was replaced: %+v, %v", f, err)
	}

	err = cmdProfile([]string{"create", "y", "--auth", "oidc", "--directory", dir.URL, "--issuer", "https://c.example"})
	if err == nil || !strings.Contains(err.Error(), "does not list issuer") {
		t.Fatalf("an unlisted issuer: %v", err)
	}
}

// An older directory (404) or an empty list names the flags to pass, and
// no profile is written.
func TestProfileCreateWithoutAProviderList(t *testing.T) {
	isolatedProfiles(t)
	for name, c := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"older directory": {http.StatusNotFound, "", "older statefs"},
		"empty list":      {http.StatusOK, `{"providers":[]}`, "lists no sign-in provider"},
		"server error":    {http.StatusBadGateway, "", "502"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _ := providersDirectory(t, c.status, c.body)
			err := cmdProfile([]string{"create", "z", "--auth", "oidc", "--directory", dir.URL})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}

			if _, _, err := profile.Load("z"); err == nil {
				t.Fatal("a profile was written")
			}
		})
	}
}

// alwaysOn is pkg/scope's answer when nothing is set.
func alwaysOn(string, string) scope.Answer {
	return scope.Answer{On: true, Source: scope.SourceBuiltIn}
}

// With no --auth a profile signs in (oidc). A named directory that lists
// a provider gives an oidc profile; one that lists none gives a keypair
// profile, so a local demo still works. With no --directory the profile is
// statefs.io's, and a failure there is an error, never a quiet keypair
// profile.
func TestProfileCreateDefaultsToOIDC(t *testing.T) {
	isolatedProfiles(t)

	dir, _ := providersDirectory(t, http.StatusOK, oneProvider)
	if err := cmdProfile([]string{"create", "hosted", "--directory", dir.URL}); err != nil {
		t.Fatal(err)
	}

	if f, _, err := profile.Load("hosted"); err != nil || !f.UsesOIDC() || f.Auth.Issuer != "https://idp.example" {
		t.Fatalf("hosted profile %+v, %v; want oidc from the directory's provider", f, err)
	}

	none, _ := providersDirectory(t, http.StatusOK, `{"providers":[]}`)
	if err := cmdProfile([]string{"create", "local", "--directory", none.URL}); err != nil {
		t.Fatal(err)
	}

	if f, _, err := profile.Load("local"); err != nil || f.UsesOIDC() || f.Directory != none.URL {
		t.Fatalf("local profile %+v, %v; want keypair on %s", f, err, none.URL)
	}

	if err := cmdProfile([]string{"create", "default"}); err == nil {
		t.Fatal("create with no --directory and statefs.io unreachable succeeded; want an error")
	}

	if _, _, err := profile.Load("default"); err == nil {
		t.Fatal("a failed create left a profile behind")
	}
}

// A directory that refuses this parley as too old also lists no provider
// for it. profile create stops there and makes no key profile: that
// profile would only fail at enroll, and the person must upgrade first.
func TestProfileCreateStopsWhenParleyIsTooOld(t *testing.T) {
	isolatedProfiles(t)
	clientver.Reset()
	t.Cleanup(clientver.Reset)

	dir, _ := providersDirectory(t, http.StatusUpgradeRequired,
		`{"error":"client_too_old","client":"parley","version":"0.9.9","min":"0.10.0"}`)
	err := cmdProfile([]string{"create", "floor", "--directory", dir.URL})
	if e, ok := clientver.AsTooOld(err); !ok || e.Min != "0.10.0" {
		t.Fatalf("create on a directory that refuses this parley: %v; want the too-old error, needs 0.10.0", err)
	}

	if _, _, err := profile.Load("floor"); err == nil {
		t.Fatal("a refused create left a key profile behind")
	}
}
