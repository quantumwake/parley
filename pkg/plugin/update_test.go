package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/profile"
)

// fakeReleases is a stand-in for GitHub's "latest release" route. It answers
// status and body, counts the requests, and records the last one's headers.
// ReleaseAPI points at it for the test and is put back after.
type fakeReleases struct {
	hits    atomic.Int32
	headers atomic.Pointer[http.Header]
}

func releaseServer(t *testing.T, status int, body string) *fakeReleases {
	t.Helper()
	f := &fakeReleases{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		h := r.Header.Clone()
		f.headers.Store(&h)
		if r.URL.Path != "/repos/quantumwake/parley/releases/latest" {
			http.NotFound(w, r)
			return
		}

		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	prev := ReleaseAPI
	ReleaseAPI = ts.URL + "/repos/quantumwake/parley/releases/latest"
	t.Cleanup(func() { ReleaseAPI = prev })
	return f
}

// upgradeWorld is a temp HOME with nothing chosen, the check switched on,
// a data directory, and this build at 0.3.105.
func upgradeWorld(t *testing.T) Env {
	t.Helper()
	profileWorld(t)
	t.Setenv(UpgradeOptOutEnv, "")
	prev := ClientVersion
	ClientVersion = "0.3.105"
	t.Cleanup(func() { ClientVersion = prev })
	return Env{DataDir: t.TempDir()}
}

func release(tag string) string {
	b, _ := json.Marshal(map[string]any{"tag_name": tag, "draft": false, "prerelease": false})
	return string(b)
}

func TestUpgradeAvailableIsSemver(t *testing.T) {
	cases := []struct {
		current, latest string
		want            bool
	}{
		{"0.3.105", "0.3.106", true},
		{"0.3.105", "v0.3.106", true},
		{"0.3.105", "0.4.0", true},
		{"0.3.105", "1.0.0", true},
		{"0.3.9", "0.3.10", true}, // numbers, not strings
		{"0.3.105", "0.3.105", false},
		{"0.3.105", "v0.3.105", false},
		{"0.3.106", "0.3.105", false},
		{"0.10.0", "0.9.99", false},
		{"0.3.105", "0.3.106-rc.1", false}, // a pre-release is never offered
		{"0.3.105", "0.4.0-beta", false},
		{"0.3.106-dev", "0.3.106", true}, // a pre-release build is behind its release
		{"0.3.105", "0.3.106+build.7", true},
		{"0.3.105", "", false},
		{"0.3.105", "latest", false},
		{"0.3.105", "0.3", false},
		{"0.3.105", "0.3.+6", false},
		{"0.3.105", "0.3.106.1", false},
		{"", "0.3.106", false}, // an unknown build never nags
		{"dev", "0.3.106", false},
	}
	for _, c := range cases {
		if got := UpgradeAvailable(c.current, c.latest); got != c.want {
			t.Errorf("UpgradeAvailable(%q, %q) = %v, want %v", c.current, c.latest, got, c.want)
		}
	}
}

// A newer release is fetched once, cached, and named with an upgrade step.
// The request carries a generic User-Agent and nothing that says who asks.
func TestUpgradeCheckFetchesCachesAndSendsNoIdentity(t *testing.T) {
	env := upgradeWorld(t)
	f := releaseServer(t, http.StatusOK, release("v0.3.106"))

	RefreshUpgrade(context.Background(), env)
	if f.hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", f.hits.Load())
	}

	h := *f.headers.Load()
	if h.Get("User-Agent") != "parley-upgrade-check" {
		t.Fatalf("User-Agent = %q", h.Get("User-Agent"))
	}

	for _, k := range []string{"Authorization", "Cookie", "X-Statefs-Tenant"} {
		if h.Get(k) != "" {
			t.Fatalf("the release request carried %s", k)
		}
	}

	if LatestKnown(env) != "0.3.106" {
		t.Fatalf("cache = %q", LatestKnown(env))
	}

	n := UpdateNotice(env, ClientVersion)
	if !strings.Contains(n, "parley 0.3.106 is available (this is 0.3.105)") || !strings.Contains(n, "releases/tag/v0.3.106") {
		t.Fatalf("notice: %q", n)
	}

	// Within the day nothing asks again, however many commands run.
	RefreshUpgrade(context.Background(), env)
	RefreshUpgradeInBackground(env)
	if f.hits.Load() != 1 {
		t.Fatalf("hits = %d after a fresh cache, want 1", f.hits.Load())
	}
}

// While the repository is private GitHub answers 404 to a request without a
// token: nothing is learned, nothing is said, and the attempt still counts,
// so the machine does not ask on every command.
func TestPrivateRepositoryStaysQuiet(t *testing.T) {
	env := upgradeWorld(t)
	f := releaseServer(t, http.StatusNotFound, `{"message":"Not Found"}`)

	if got := FetchUpgrade(context.Background(), env); got != "" {
		t.Fatalf("a 404 answered %q", got)
	}

	if n := UpdateNotice(env, ClientVersion); n != "" {
		t.Fatalf("notice while private: %q", n)
	}

	RefreshUpgrade(context.Background(), env)
	if f.hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1: a failed attempt must hold for the day", f.hits.Load())
	}
}

// A failed check keeps the release already known rather than forgetting it.
func TestAFailedCheckKeepsTheKnownRelease(t *testing.T) {
	env := upgradeWorld(t)
	writeUpdateCache(env, updateCache{Latest: "0.3.106", FetchedMs: time.Now().Add(-48 * time.Hour).UnixMilli()})
	releaseServer(t, http.StatusForbidden, `{"message":"API rate limit exceeded"}`)

	RefreshUpgrade(context.Background(), env)
	if LatestKnown(env) != "0.3.106" {
		t.Fatalf("cache = %q after a 403", LatestKnown(env))
	}
}

func TestPrereleasesAndDraftsAreNeverOffered(t *testing.T) {
	for _, body := range []string{
		`{"tag_name":"v0.3.106","prerelease":true}`,
		`{"tag_name":"v0.3.106","draft":true}`,
		`{"tag_name":"v0.3.106-rc.1"}`,
		`{"tag_name":"nightly"}`,
		`not json`,
	} {
		env := upgradeWorld(t)
		releaseServer(t, http.StatusOK, body)
		if got := FetchUpgrade(context.Background(), env); got != "" {
			t.Fatalf("%s answered %q", body, got)
		}

		if n := UpdateNotice(env, ClientVersion); n != "" {
			t.Fatalf("%s: notice %q", body, n)
		}
	}
}

// A profile whose fence does not let the release host through never asks.
// The fake server is on loopback, which a loopback fence would dial, so a
// hit here can only mean the check ignored the profile's rule.
func TestFencedProfileNeverChecks(t *testing.T) {
	env := upgradeWorld(t)
	env.Profile = Profile{Name: "kind", File: profile.File{Network: profile.Network{Scope: "loopback"}}}
	f := releaseServer(t, http.StatusOK, release("v0.3.106"))

	RefreshUpgrade(context.Background(), env)
	FetchUpgrade(context.Background(), env)
	spawned := 0
	prev := UpgradeSpawn
	UpgradeSpawn = func(Env) error { spawned++; return nil }
	t.Cleanup(func() { UpgradeSpawn = prev })
	RefreshUpgradeInBackground(env)

	if f.hits.Load() != 0 || spawned != 0 {
		t.Fatalf("a fenced profile checked: hits=%d spawned=%d", f.hits.Load(), spawned)
	}

	if _, err := os.Stat(updateCachePath(env)); err == nil {
		t.Fatal("a fenced profile wrote the release cache")
	}

	env.Refused = os.ErrPermission
	env.Profile = Profile{}
	FetchUpgrade(context.Background(), env)
	if f.hits.Load() != 0 {
		t.Fatal("a refused profile checked")
	}
}

// The environment variable and `parley disable upgrade-check` each stop the
// requests and the notices, including a notice already in the cache.
func TestUpgradeCheckOptOut(t *testing.T) {
	for name, set := range map[string]func(*testing.T, *Env){
		"env":     func(t *testing.T, _ *Env) { t.Setenv(UpgradeOptOutEnv, "1") },
		"disable": func(_ *testing.T, e *Env) { e.FeaturesOff = []string{UpgradeFeature} },
		"features": func(t *testing.T, _ *Env) {
			t.Setenv("PARLEY_FEATURES", "doorbell")
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := upgradeWorld(t)
			set(t, &env)
			writeUpdateCache(env, updateCache{Latest: "0.3.106", FetchedMs: time.Now().Add(-48 * time.Hour).UnixMilli()})
			f := releaseServer(t, http.StatusOK, release("v0.3.107"))
			spawned := 0
			prev := UpgradeSpawn
			UpgradeSpawn = func(Env) error { spawned++; return nil }
			t.Cleanup(func() { UpgradeSpawn = prev })

			RefreshUpgrade(context.Background(), env)
			RefreshUpgradeInBackground(env)
			if f.hits.Load() != 0 || spawned != 0 {
				t.Fatalf("opted out but checked: hits=%d spawned=%d", f.hits.Load(), spawned)
			}

			if n := UpdateNotice(env, ClientVersion); n != "" {
				t.Fatalf("opted out but noticed: %q", n)
			}

			if c := upgradeContext(env, ClientVersion); c != "" {
				t.Fatalf("opted out but told the agent: %q", c)
			}
		})
	}

	if !DefaultOn(UpgradeFeature) || !KnownFeature(UpgradeFeature) {
		t.Fatal("upgrade-check must be a known feature, on by default")
	}
}

// A stale cache is refreshed in the background once: the attempt is
// stamped before the spawn, so a second session start does not spawn again.
func TestBackgroundRefreshSpawnsOncePerDay(t *testing.T) {
	env := upgradeWorld(t)
	f := releaseServer(t, http.StatusOK, release("v0.3.106"))
	spawned := 0
	prev := UpgradeSpawn
	UpgradeSpawn = func(Env) error { spawned++; return nil }
	t.Cleanup(func() { UpgradeSpawn = prev })

	RefreshUpgradeInBackground(env)
	RefreshUpgradeInBackground(env)
	if spawned != 1 {
		t.Fatalf("spawned %d times, want 1", spawned)
	}

	if f.hits.Load() != 0 {
		t.Fatal("the background refresh asked from the calling process")
	}
}

// The hook reads the cache only: a session start names the newer release
// and the step, asks the agent to ask, and never waits on the network.
func TestSessionStartTellsTheAgentToAsk(t *testing.T) {
	env := upgradeWorld(t)
	env.IdentityPath = filepath.Join(t.TempDir(), "identity")
	writeUpdateCache(env, updateCache{Latest: "0.3.106", FetchedMs: time.Now().UnixMilli()})
	f := releaseServer(t, http.StatusOK, release("v0.3.107"))

	o := run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s1"})
	for _, want := range []string{
		"A newer parley is released: 0.3.106 (this machine runs 0.3.105)",
		"ask whether they want to upgrade",
		"Do not upgrade without their yes",
	} {
		if !strings.Contains(o.AdditionalContext, want) {
			t.Fatalf("context lacks %q:\n%s", want, o.AdditionalContext)
		}
	}

	if f.hits.Load() != 0 {
		t.Fatal("the SessionStart hook asked the release list itself")
	}
}

func TestSessionStartIsQuietWhenCurrent(t *testing.T) {
	env := upgradeWorld(t)
	env.IdentityPath = filepath.Join(t.TempDir(), "identity")
	writeUpdateCache(env, updateCache{Latest: "0.3.105", FetchedMs: time.Now().UnixMilli()})

	o := run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s1"})
	if strings.Contains(o.AdditionalContext, "newer parley") {
		t.Fatalf("an equal release was offered:\n%s", o.AdditionalContext)
	}
}

func TestStatusLineBadge(t *testing.T) {
	env := upgradeWorld(t)
	if b := upgradeBadge(env, ClientVersion); b != "" {
		t.Fatalf("badge with no cache: %q", b)
	}

	writeUpdateCache(env, updateCache{Latest: "0.3.106", FetchedMs: time.Now().UnixMilli()})
	var out strings.Builder
	if err := StatusLineWho(env, &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "parley 0.3.106 available") {
		t.Fatalf("status line: %q", out.String())
	}
}

func TestInstallOfNamesTheUpgradeStep(t *testing.T) {
	home := filepath.FromSlash("/home/u")
	cases := []struct {
		self   string
		plugin bool
		want   Install
	}{
		{filepath.Join(home, ".claude", "plugins", "data", "parley-parley", "bin", "parley"), false, InstallPlugin},
		{filepath.Join(home, ".statefs-ai", "bin", "parley"), false, InstallScript},
		{filepath.Join(home, ".statefs-ai", "bin", "parley"), true, InstallPlugin}, // the plugin owns the binary
		{filepath.Join(home, "go", "bin", "parley"), false, InstallOther},
		{filepath.Join(home, ".statefs-ai", "bin-old", "parley"), false, InstallOther},
		{"", false, InstallOther},
	}
	for _, c := range cases {
		if got := installOf(c.self, home, c.plugin); got != c.want {
			t.Errorf("installOf(%q, plugin=%v) = %v, want %v", c.self, c.plugin, got, c.want)
		}
	}

	if s := UpgradeStep(InstallPlugin, "0.3.106"); !strings.Contains(s, "claude plugin update parley@parley") || !strings.Contains(s, "parley upgrade") {
		t.Fatalf("plugin step: %s", s)
	}

	if s := UpgradeStep(InstallScript, "0.3.106"); !strings.Contains(s, "re-run the installer") {
		t.Fatalf("script step: %s", s)
	}

	if s := UpgradeStep(InstallOther, "0.3.106"); !strings.Contains(s, "https://github.com/quantumwake/parley/releases/tag/v0.3.106") {
		t.Fatalf("other step: %s", s)
	}
}

// The plugin registry decides the plugin case even for a binary that lives
// in ~/.statefs-ai/bin (a temp HOME here, never the real one).
func TestClaudePluginRegistryIsRead(t *testing.T) {
	home := profileWorld(t)
	if claudePluginInstalled(home) {
		t.Fatal("an empty home has the plugin")
	}

	reg := filepath.Join(home, ".claude", "plugins", "installed_plugins.json")
	if err := os.MkdirAll(filepath.Dir(reg), 0o700); err != nil {
		t.Fatal(err)
	}

	// Without the plugin, a binary in ~/.statefs-ai/bin reached through a
	// link is the install script's, even where HOME itself is a link
	// (/var -> /private/var on macOS).
	bin := filepath.Join(home, ".statefs-ai", "bin", "parley")
	if err := os.MkdirAll(filepath.Dir(bin), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(bin, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(home, "parley-link")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CLAUDE_PLUGIN_ROOT", "")
	if got := InstallOf(Env{Self: link}); got != InstallScript {
		t.Fatalf("InstallOf(link) = %v, want the install script", got)
	}

	if err := os.WriteFile(reg, []byte(`{"version":2,"plugins":{"parley@parley":[{"installPath":"/x"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if !claudePluginInstalled(home) {
		t.Fatal("the registry lists parley@parley")
	}

	if got := InstallOf(Env{Self: link}); got != InstallPlugin {
		t.Fatalf("InstallOf = %v, want the plugin", got)
	}
}

// The detached refresh never runs a test binary: that would start the
// whole suite again in the background.
func TestSpawnRefusesATestBinary(t *testing.T) {
	if err := spawnUpgradeCheck(Env{Self: "/tmp/plugin.test"}); err != nil {
		t.Fatal(err)
	}
}
