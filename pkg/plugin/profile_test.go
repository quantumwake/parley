package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/profile"
)

// profileWorld is a machine with nothing on it: a temp HOME, no ambient
// STATEFS_*/PARLEY_* variables, no session, a temp working directory, and
// the fence and the process's profile choice put back afterwards.
func profileWorld(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	clear := append(slices.Clone(ambientVars),
		"PARLEY_HOME", "PARLEY_PROFILE", "PARLEY_IDENTITY", "PARLEY_SESSION", "PARLEY_FEATURES",
		"CLAUDE_CODE_SESSION_ID", "GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "ANTIGRAVITY_SOURCE_METADATA")
	for _, k := range clear {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}

	t.Chdir(t.TempDir())
	prev := netfence.Current()
	t.Cleanup(func() {
		netfence.Set(prev)
		SetProfileFlag("")
		setProfileHints("", "")
	})
	return home
}

func makeProfile(t *testing.T, name, directory string, mutate func(*profile.File)) profile.Paths {
	t.Helper()
	f := profile.File{Name: name, Directory: directory, Network: profile.Network{Scope: "loopback"}}
	if mutate != nil {
		mutate(&f)
	}

	if err := profile.Create(f); err != nil {
		t.Fatal(err)
	}

	return profile.PathsFor(name)
}

func writeIdentity(t *testing.T, path, username, directory string) {
	t.Helper()
	f, err := identityfile.Generate(username)
	if err != nil {
		t.Fatal(err)
	}

	f.Directory = directory
	if err := identityfile.Write(path, f); err != nil {
		t.Fatal(err)
	}
}

// TestLegacyIsTodayExactly is the golden for existing installs: with no
// ~/.parley, every path and every environment rule is what parley did
// before profiles, and nothing new is created.
func TestLegacyIsTodayExactly(t *testing.T) {
	home := profileWorld(t)
	cfgPath := filepath.Join(home, ".statefs-ai", "config.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"directory":"https://dir.example/","tenant":"acme","features":["doorbell"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	env := EnvFromProcess()
	want := map[string][2]string{
		"profile":     {env.Profile.Label(), "legacy"},
		"source":      {string(env.Profile.Source), string(profile.SourceLegacy)},
		"config":      {ConfigPath(), cfgPath},
		"directory":   {env.Directory, "https://dir.example"},
		"tenant":      {env.Tenant, "acme"},
		"identity":    {env.IdentityPath, filepath.Join(home, ".statefs", "identity")},
		"data":        {env.DataDir, filepath.Join(home, ".statefs-ai")},
		"tokens":      {tokenRoot(env), filepath.Join(home, ".statefs-ai")},
		"statefs.ai":  {env.StatefsAI, ""},
		"base":        {statefsAIBase(env), ""},
		"identityarg": {IdentityArg("bot"), filepath.Join(home, ".statefs", "identities", "bot", "identity")},
		"network":     {netfence.Current().String(), "any"},
	}
	for k, v := range want {
		if v[0] != v[1] {
			t.Errorf("%s = %q, want %q", k, v[0], v[1])
		}
	}

	child, childErr := childEnviron(env)
	// statefs.ai has no default since 0.4.0, so presence is off until it
	// is named (TestStatefsAIIsOffOnAnEnrolledLegacyMachine).
	if presenceOn(env) || env.Refused != nil || childErr != nil || !slices.Contains(child, "PARLEY_PROFILE=legacy") || IgnoredEnv(env.Profile) != nil {
		t.Fatalf("legacy: presence %v, refused %v, child env %v (%v), ignored %v", presenceOn(env), env.Refused, child, childErr, IgnoredEnv(env.Profile))
	}

	if !slices.Equal(env.Features, []string{"doorbell"}) {
		t.Fatalf("features = %v", env.Features)
	}

	// Every environment variable still wins, exactly as before.
	t.Setenv("STATEFS_DIRECTORY", "https://env.example/")
	t.Setenv("STATEFS_KEY_FILE", "/k/env")
	t.Setenv("STATEFS_TENANT", "t-env")
	t.Setenv("STATEFS_AI_APP", "https://ai.env/")
	t.Setenv("STATEFS_AI_DATA", filepath.Join(home, "data-env"))
	t.Setenv("STATEFS_AI_STORE", "file:/tmp/x")
	env = EnvFromProcess()
	if env.Directory != "https://env.example" || env.IdentityPath != "/k/env" || env.Tenant != "t-env" ||
		env.StatefsAI != "https://ai.env" || env.DataDir != filepath.Join(home, "data-env") || fileStore(env) != "file:/tmp/x" || !keyFileFromEnv(env) {
		t.Fatalf("legacy env rules changed: %+v", env)
	}
	if !presenceOn(env) {
		t.Fatal("STATEFS_AI_APP set: presence must be on for the legacy layout")
	}

	alt := filepath.Join(home, "alt.json")
	t.Setenv("STATEFS_AI_CONFIG", alt)
	if ConfigPath() != alt {
		t.Fatalf("STATEFS_AI_CONFIG not honoured: %s", ConfigPath())
	}

	// A legacy identity enrolled elsewhere keeps working: legacy checks nothing.
	writeIdentity(t, filepath.Join(home, ".statefs", "identity"), "alice", "https://other.example")
	if err := IdentityFits(Env{IdentityPath: filepath.Join(home, ".statefs", "identity"), Directory: "https://dir.example"}); err != nil {
		t.Fatalf("legacy refused an identity: %v", err)
	}

	if _, err := os.Stat(filepath.Join(home, ".parley")); !os.IsNotExist(err) {
		t.Fatalf("a legacy run created ~/.parley (%v)", err)
	}
}

func TestNamedProfileOwnsItsPaths(t *testing.T) {
	home := profileWorld(t)
	paths := makeProfile(t, "kind", "http://127.0.0.1:30080/", func(f *profile.File) { f.Tenant = "demo" })
	writeIdentity(t, filepath.Join(home, ".statefs", "identity"), "prod-me", "https://prod.example")
	writeIdentity(t, filepath.Join(home, ".statefs", "identities", "prod-bot", "identity"), "prod-bot", "https://prod.example")
	writeIdentity(t, paths.DefaultIdentity, "kind-me", "http://127.0.0.1:30080")
	writeIdentity(t, filepath.Join(paths.Identities, "agent", "identity"), "kind-agent", "http://127.0.0.1:30080")

	t.Setenv("PARLEY_PROFILE", "kind")
	env := EnvFromProcess()
	if env.Refused != nil {
		t.Fatal(env.Refused)
	}

	if env.Directory != "http://127.0.0.1:30080" || env.Tenant != "demo" || env.IdentityPath != paths.DefaultIdentity ||
		env.DataDir != paths.Data || tokenRoot(env) != paths.Root || ConfigPath() != paths.Config {
		t.Fatalf("named env: %+v (config %s)", env, ConfigPath())
	}

	if netfence.Current().Scope != netfence.Loopback {
		t.Fatalf("fence = %s, want loopback", netfence.Current())
	}

	var names []string
	for _, id := range Identities(env.IdentityPath) {
		names = append(names, id.Username)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"kind-agent", "kind-me"}) {
		t.Fatalf("identities = %v; a profile lists only its own", names)
	}

	if got, err := childEnviron(env); err != nil || !slices.Contains(got, "PARLEY_PROFILE=kind") {
		t.Fatalf("a child would not act for the profile: %v", got)
	}
}

// TestNamedProfileSkipsTheLegacyMigration: the pre-0.2 plugin data is
// adopted into the legacy data dir only, never into a profile's.
func TestNamedProfileSkipsTheLegacyMigration(t *testing.T) {
	home := profileWorld(t)
	old := filepath.Join(home, ".claude", "plugins", "data", "statefs-ai-statefs-ai", "subscriptions")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "general"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	paths := makeProfile(t, "kind", "http://127.0.0.1:30080", nil)
	t.Setenv("PARLEY_PROFILE", "kind")
	_ = EnvFromProcess()
	if _, err := os.Stat(filepath.Join(paths.Data, "subscriptions")); !os.IsNotExist(err) {
		t.Fatalf("legacy subscriptions were moved into the profile (%v)", err)
	}

	if _, err := os.Stat(filepath.Join(old, "general")); err != nil {
		t.Fatalf("the legacy data was touched: %v", err)
	}
}

func TestNamedProfileIgnoresTheAmbientEnvironment(t *testing.T) {
	home := profileWorld(t)
	paths := makeProfile(t, "kind-ambient", "http://127.0.0.1:30080", nil)
	t.Setenv("PARLEY_PROFILE", "kind-ambient")
	ambient := map[string]string{
		"STATEFS_DIRECTORY":  "https://prod.example",
		"STATEFS_KEY_FILE":   filepath.Join(home, ".statefs", "identity"),
		"STATEFS_TENANT":     "prod",
		"STATEFS_ENROLL_URL": "https://prod.example/enroll#en_x",
		"STATEFS_AI_APP":     "https://app.statefs.ai",
		"STATEFS_AI_CONFIG":  filepath.Join(home, "prod.json"),
		"STATEFS_AI_DATA":    filepath.Join(home, ".statefs-ai"),
		"STATEFS_AI_STORE":   "file:/tmp/prod",
	}
	for k, v := range ambient {
		t.Setenv(k, v)
	}

	// The warning is once per process: forget what an earlier run said.
	warned.Clear()
	t.Cleanup(warned.Clear)
	stderr := captureStderr(t, func() { _ = EnvFromProcess() })
	env := EnvFromProcess()
	if env.Directory != "http://127.0.0.1:30080" || env.IdentityPath != paths.DefaultIdentity || env.Tenant != "" ||
		env.DataDir != paths.Data || env.StatefsAI != "" || env.EnrollURL != "" || fileStore(env) != "" || keyFileFromEnv(env) || ConfigPath() != paths.Config {
		t.Fatalf("the ambient environment leaked into the profile: %+v", env)
	}

	if got := IgnoredEnv(env.Profile); len(got) != len(ambient) {
		t.Fatalf("ignored = %v, want all of %d", got, len(ambient))
	}

	if strings.Count(stderr, "\n") != 1 || !strings.Contains(stderr, "profile kind-ambient ignores STATEFS_") {
		t.Fatalf("warning = %q; want one line naming what was ignored", stderr)
	}

	// The second call in the same process says nothing again.
	if again := captureStderr(t, func() { _ = EnvFromProcess() }); again != "" {
		t.Fatalf("warned twice: %q", again)
	}
}

func TestAllowEnvOverrideHonoursTheEnvironment(t *testing.T) {
	home := profileWorld(t)
	makeProfile(t, "kind-open", "http://127.0.0.1:30080", func(f *profile.File) { f.AllowEnvOverride = true })
	t.Setenv("PARLEY_PROFILE", "kind-open")
	t.Setenv("STATEFS_DIRECTORY", "http://127.0.0.1:9999")
	t.Setenv("STATEFS_TENANT", "t2")
	t.Setenv("STATEFS_AI_APP", "https://app.statefs.ai")
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(home, "prod.json"))
	env := EnvFromProcess()
	if env.Directory != "http://127.0.0.1:9999" || env.Tenant != "t2" {
		t.Fatalf("allow_env_override ignored the environment: %+v", env)
	}

	if env.StatefsAI != "" {
		t.Fatalf("STATEFS_AI_APP turned statefs.ai on: %q; only the profile can", env.StatefsAI)
	}

	if ConfigPath() != profile.PathsFor("kind-open").Config {
		t.Fatalf("STATEFS_AI_CONFIG moved a named profile's config to %s", ConfigPath())
	}
}

// TestStatefsAIIsOffOnAnEnrolledLegacyMachine: a machine that enrolled a
// key with no profile (the install script's one-step enroll) and set no
// statefs.ai sends nothing to statefs.ai: no presence, persona, workflow or
// channel read. Setting it in the config turns it on.
func TestStatefsAIIsOffOnAnEnrolledLegacyMachine(t *testing.T) {
	home := profileWorld(t)
	t.Setenv("STATEFS_AI_APP", "")
	os.Unsetenv("STATEFS_AI_APP")
	var hits atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer ai.Close()

	key := filepath.Join(home, ".statefs", "identity")
	writeIdentity(t, key, "legacy-me", "http://127.0.0.1:30080")
	if err := SaveConfig(Config{Directory: "http://127.0.0.1:30080", Identity: key}); err != nil {
		t.Fatal(err)
	}

	env := EnvFromProcess()
	env.Session = "s1"
	if env.Profile.Named() {
		t.Fatalf("want the legacy layout, got profile %s", env.Profile.Label())
	}

	spawned := 0
	prevSpawn := presenceSpawn
	presenceSpawn = func(Env, string, string) error { spawned++; return nil }
	t.Cleanup(func() { presenceSpawn = prevSpawn })

	if env.StatefsAI != "" || presenceOn(env) || statefsAIBase(env) != "" {
		t.Fatalf("statefs.ai on for an enrolled legacy machine: %q, base %q", env.StatefsAI, statefsAIBase(env))
	}

	ctx := context.Background()
	if _, err := agentClient(env, time.Second); !errors.Is(err, ErrStatefsAIOff) {
		t.Fatalf("agentClient = %v, want ErrStatefsAIOff", err)
	}
	if err := sendPresence(ctx, env, "listening"); !errors.Is(err, ErrStatefsAIOff) {
		t.Fatalf("sendPresence = %v", err)
	}
	if _, err := fetchPersonaFromAPI(ctx, env, "seat"); !errors.Is(err, ErrStatefsAIOff) {
		t.Fatalf("persona = %v", err)
	}
	if _, err := fetchWorkflowFromAPI(ctx, env, "ns"); !errors.Is(err, ErrStatefsAIOff) {
		t.Fatalf("workflow = %v", err)
	}

	hookPresence(env, "thinking", "", time.Now())
	touchPresence(env, "listening")
	_ = personaContext(ctx, env)
	_ = workflowContext(ctx, env)
	_ = joinGranted(ctx, env)
	time.Sleep(50 * time.Millisecond) // a touchPresence goroutine would have run
	if spawned != 0 || hits.Load() != 0 {
		t.Fatalf("spawned %d presence pings, statefs.ai saw %d requests; want none", spawned, hits.Load())
	}

	// `parley config --statefs-ai URL` writes the config: then it is on.
	if err := SaveConfig(Config{Directory: "http://127.0.0.1:30080", Identity: key, StatefsAI: ai.URL}); err != nil {
		t.Fatal(err)
	}
	env = EnvFromProcess()
	if c, err := agentClient(env, time.Second); err != nil || c.Base != ai.URL || !presenceOn(env) {
		t.Fatalf("with statefs_ai in the config: client %+v, %v, presence %v", c, err, presenceOn(env))
	}
}

// TestStatefsAIIsOffInANamedProfile: without a statefs_ai block, presence,
// persona, workflow and channel reads send nothing, even with
// STATEFS_AI_APP set and an identity that would sign in.
func TestStatefsAIIsOffInANamedProfile(t *testing.T) {
	profileWorld(t)
	var hits atomic.Int32
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer ai.Close()

	paths := makeProfile(t, "kind", "http://127.0.0.1:30080", nil)
	writeIdentity(t, paths.DefaultIdentity, "kind-me", "http://127.0.0.1:30080")
	t.Setenv("PARLEY_PROFILE", "kind")
	t.Setenv("STATEFS_AI_APP", ai.URL)
	env := EnvFromProcess()
	env.Session = "s1"

	spawned := 0
	prevSpawn := presenceSpawn
	presenceSpawn = func(Env, string, string) error { spawned++; return nil }
	t.Cleanup(func() { presenceSpawn = prevSpawn })

	if presenceOn(env) || statefsAIBase(env) != "" {
		t.Fatalf("statefs.ai on: base %q", statefsAIBase(env))
	}

	if _, err := agentClient(env, time.Second); !errors.Is(err, ErrStatefsAIOff) {
		t.Fatalf("agentClient = %v, want ErrStatefsAIOff", err)
	}

	ctx := context.Background()
	if err := sendPresence(ctx, env, "listening"); !errors.Is(err, ErrStatefsAIOff) {
		t.Fatalf("sendPresence = %v", err)
	}
	if _, err := fetchPersonaFromAPI(ctx, env, "seat"); !errors.Is(err, ErrStatefsAIOff) {
		t.Fatalf("persona = %v", err)
	}
	if _, err := fetchWorkflowFromAPI(ctx, env, "ns"); !errors.Is(err, ErrStatefsAIOff) {
		t.Fatalf("workflow = %v", err)
	}

	hookPresence(env, "thinking", "", time.Now())
	touchPresence(env, "listening")
	_ = personaContext(ctx, env)
	_ = workflowContext(ctx, env)
	_ = joinGranted(ctx, env)
	time.Sleep(50 * time.Millisecond) // a touchPresence goroutine would have run

	if spawned != 0 || hits.Load() != 0 {
		t.Fatalf("spawned %d presence pings, statefs.ai saw %d requests; want none", spawned, hits.Load())
	}

	// With the block, the same profile talks to the statefs.ai it names.
	p := profile.PathsFor("kind")
	f, _, _ := profile.Load("kind")
	f.StatefsAI = &profile.StatefsAI{API: ai.URL}
	if err := profile.Save(f); err != nil {
		t.Fatal(err)
	}
	netfence.Set(netfence.Policy{Scope: netfence.Loopback})
	env = EnvFromProcess()
	c, err := agentClient(env, time.Second)
	if err != nil || c.Base != ai.URL || c.CacheDir != p.Root || !presenceOn(env) {
		t.Fatalf("with statefs_ai: client %+v, %v, presence %v", c, err, presenceOn(env))
	}
}

func TestIdentityFromAnotherInstallationIsRefused(t *testing.T) {
	profileWorld(t)
	paths := makeProfile(t, "kind", "http://127.0.0.1:30080", nil)
	t.Setenv("PARLEY_PROFILE", "kind")

	cases := []struct {
		directory string
		ok        bool
	}{
		{"https://prod.example", false},
		{"", false},
		{"HTTP://127.0.0.1:30080/", true},
	}
	for _, c := range cases {
		writeIdentity(t, paths.DefaultIdentity, "me", c.directory)
		env := EnvFromProcess()
		err := IdentityFits(env)
		_, storeErr := StoreFromEnv(env)
		if c.ok != (err == nil) || c.ok != (storeErr == nil) {
			t.Fatalf("identity enrolled with %q: fits %v, store %v; want ok=%v", c.directory, err, storeErr, c.ok)
		}

		if !c.ok && !errors.Is(err, ErrIdentityElsewhere) {
			t.Fatalf("refusal %v is not ErrIdentityElsewhere", err)
		}
	}
}

// TestPinsResolveOnlyWithinTheProfile: PARLEY_IDENTITY, a session pin and
// a project pin can name only the profile's own identities.
func TestPinsResolveOnlyWithinTheProfile(t *testing.T) {
	home := profileWorld(t)
	paths := makeProfile(t, "kind", "http://127.0.0.1:30080", nil)
	prodBot := filepath.Join(home, ".statefs", "identities", "bot", "identity")
	writeIdentity(t, prodBot, "prod-bot", "https://prod.example")
	writeIdentity(t, paths.DefaultIdentity, "kind-me", "http://127.0.0.1:30080")
	writeIdentity(t, filepath.Join(paths.Identities, "agent", "identity"), "kind-agent", "http://127.0.0.1:30080")
	t.Setenv("PARLEY_PROFILE", "kind")
	base := EnvFromProcess()

	for _, pin := range []string{"bot", prodBot, "~/.statefs/identities/bot/identity"} {
		t.Setenv("PARLEY_IDENTITY", pin)
		if got := base.ResolveActing("", ""); got.IdentityPath != paths.DefaultIdentity {
			t.Fatalf("PARLEY_IDENTITY=%s moved the profile to %s", pin, got.IdentityPath)
		}
	}

	t.Setenv("PARLEY_IDENTITY", "agent")
	if got := base.ResolveActing("", ""); got.IdentityPath != filepath.Join(paths.Identities, "agent", "identity") || got.Directory != base.Directory {
		t.Fatalf("a profile identity pin: %+v", got)
	}
	t.Setenv("PARLEY_IDENTITY", "")

	sid := "sess-1"
	if err := os.MkdirAll(filepath.Join(sessionsDir(base), sid), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(actingIdentityPath(base, sid), []byte(prodBot+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := base.ResolveActing(sid, ""); got.IdentityPath != paths.DefaultIdentity {
		t.Fatalf("a session pin to a legacy key moved the profile to %s", got.IdentityPath)
	}

	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, projectIdentityFile), []byte("bot\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := base.ResolveActing("", cwd); got.IdentityPath != paths.DefaultIdentity {
		t.Fatalf("a project pin to a legacy name moved the profile to %s", got.IdentityPath)
	}

	if _, err := ResolveIdentity(prodBot); !errors.Is(err, ErrNoIdentity) {
		t.Fatalf("ResolveIdentity(legacy path) = %v", err)
	}
}

func TestABrokenProfileFailsClosed(t *testing.T) {
	profileWorld(t)
	t.Setenv("PARLEY_PROFILE", "gone")
	env := EnvFromProcess()
	if env.Refused == nil {
		t.Fatal("a missing profile was not refused")
	}

	if netfence.Current().Scope != netfence.Closed {
		t.Fatalf("fence = %s, want closed", netfence.Current())
	}

	if _, err := StoreFromEnv(env); err == nil {
		t.Fatal("a store was built for a missing profile")
	}

	if statefsAIBase(env) != "" || presenceOn(env) {
		t.Fatal("statefs.ai on for a missing profile")
	}

	if err := SaveConfig(Config{Directory: "https://x"}); err == nil {
		t.Fatal("SaveConfig wrote a config for a missing profile")
	}

	if msg := sessionStart(context.Background(), env, true); !strings.Contains(msg, "no such profile") {
		t.Fatalf("session start said %q", msg)
	}
}

func TestProfileConfigRoundTrip(t *testing.T) {
	profileWorld(t)
	paths := makeProfile(t, "kind", "http://127.0.0.1:30080", func(f *profile.File) {
		f.Network.AllowHosts = []string{"api.github.com"}
		f.StatefsAI = &profile.StatefsAI{API: "https://ai.example"}
	})
	t.Setenv("PARLEY_PROFILE", "kind")

	if _, err := SetFeature("daemon-relay", true); err != nil {
		t.Fatal(err)
	}

	cfg, err := ReadConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Identity = filepath.Join(paths.Identities, "agent", "identity")
	cfg.Gates = []Gate{{Name: "g", Command: "true"}}
	cfg.StatefsAI = ""
	if err := SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	f, _, err := profile.Load("kind")
	if err != nil {
		t.Fatal(err)
	}

	if f.StatefsAI != nil || f.Auth.Identity != filepath.Join("identities", "agent", "identity") || f.Auth.Kind != profile.AuthKeypair ||
		!slices.Equal(f.Network.AllowHosts, []string{"api.github.com"}) || f.Network.Scope != "loopback" || !slices.Equal(f.Features, []string{"daemon-relay"}) {
		t.Fatalf("round trip lost something: %+v", f)
	}

	env := EnvFromProcess()
	if len(env.Gates) != 1 || env.IdentityPath != cfg.Identity {
		t.Fatalf("env after save: gates %v identity %s", env.Gates, env.IdentityPath)
	}
}

// TestHookStdinSessionChoosesTheProfile: a hook learns its session from
// stdin, and a profile pinned to that session wins for the whole hook.
func TestHookStdinSessionChoosesTheProfile(t *testing.T) {
	profileWorld(t)
	paths := makeProfile(t, "kind", "http://127.0.0.1:30080", nil)
	writeIdentity(t, paths.DefaultIdentity, "kind-me", "https://prod.example") // enrolled elsewhere: refused
	if err := profile.PinSession("sess-9", "kind"); err != nil {
		t.Fatal(err)
	}

	setProfileHints("sess-9", "")
	if p := CurrentProfile(); p.Name != "kind" || p.Source != profile.SourceSession {
		t.Fatalf("with the stdin session: %+v", p)
	}
	setProfileHints("", "")
	if p := CurrentProfile(); p.Named() {
		t.Fatalf("without it: %+v", p)
	}

	prev := daemonSpawn
	daemonSpawn = func(Env, Input) error { t.Fatal("a refused identity started a daemon"); return nil }
	t.Cleanup(func() { daemonSpawn = prev })

	b, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "sess-9", "cwd": t.TempDir()})
	var out bytes.Buffer
	if err := Handle(context.Background(), EnvFromProcess(), bytes.NewReader(b), &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "another installation") {
		t.Fatalf("hook output %s; want the profile's refusal", out.String())
	}

	if _, err := os.Stat(filepath.Join(paths.Data, "hooks.log")); err != nil {
		t.Fatalf("the hook did not log into the profile's data dir: %v", err)
	}
}

// TestEveryClientIsFenced: in a loopback profile the clients parley builds
// refuse a public address before connecting, and keep refusing after the
// process has resolved another profile.
func TestEveryClientIsFenced(t *testing.T) {
	home := profileWorld(t)
	public := "http://203.0.113.7:9"
	env := Env{Directory: public, DataDir: home, StatefsAI: public,
		Profile: Profile{Name: "kind", File: profile.File{Network: profile.Network{Scope: "loopback"}}}}
	key := filepath.Join(home, "id")
	writeIdentity(t, key, "me", public)
	env.IdentityPath = key

	// The process has since moved on to an open profile: env's clients
	// must not follow it.
	netfence.Set(netfence.Policy{Scope: netfence.Any})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, err := enroll.Enroll(ctx, enroll.Request{Directory: public, Token: "en_x"}, enroll.Options{Path: filepath.Join(home, "new"), HTTP: env.HTTPClient(time.Second)})
	if !errors.Is(err, netfence.ErrRefused) {
		t.Errorf("enroll: %v", err)
	}

	if _, err := enroll.VerifyWith(ctx, env.HTTPClient(time.Second), public, key, ""); err == nil || !strings.Contains(err.Error(), "netfence") {
		t.Errorf("verify: %v", err)
	}

	if _, err := claimsOf(ctx, env); err == nil || !strings.Contains(err.Error(), "netfence") {
		t.Errorf("claims: %v", err)
	}

	if _, ok := CheckServer(ctx, env, true); ok {
		t.Error("floor check reached a public directory")
	}

	c, err := agentClient(env, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.People(ctx, "al", 5); err == nil || !strings.Contains(err.Error(), "netfence") {
		t.Errorf("statefs.ai: %v", err)
	}

	st, err := StoreFromEnv(env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Open(ctx, "x", nil); err == nil || !strings.Contains(err.Error(), "netfence") {
		t.Errorf("store: %v", err)
	}

	// The relay has no Env: it follows the process policy.
	netfence.Set(netfence.Policy{Scope: netfence.Loopback})
	res, err := relayClient.Get(public)
	if err == nil {
		res.Body.Close()
	}
	if !errors.Is(err, netfence.ErrRefused) {
		t.Errorf("relay: %v", err)
	}
}

// TestFenceFollowsTheProfileBothWays is the review's case: a long-lived
// process (the MCP server) that resolves legacy, then a profile, then
// legacy again must end on legacy's open fence, and the reverse must end
// fenced.
func TestFenceFollowsTheProfileBothWays(t *testing.T) {
	profileWorld(t)
	makeProfile(t, "kind", "http://127.0.0.1:1", nil)

	base := EnvFromProcess()
	if err := profile.UseDefault("kind"); err != nil {
		t.Fatal(err)
	}
	if e := ActingEnv(base); e.Profile.Name != "kind" || netfence.Current().Scope != netfence.Loopback {
		t.Fatalf("after use kind: %s, fence %s", e.Profile.Label(), netfence.Current())
	}

	if err := profile.UseDefault(profile.Legacy); err != nil {
		t.Fatal(err)
	}
	if e := ActingEnv(base); e.Profile.Named() || !netfence.Current().Open() {
		t.Fatalf("back to legacy: %s, fence %s (every call to statefs.io would fail)", e.Profile.Label(), netfence.Current())
	}

	_ = profile.UseDefault("kind")
	base = EnvFromProcess()
	_ = profile.UseDefault(profile.Legacy)
	_ = ActingEnv(base)
	_ = profile.UseDefault("kind")
	if e := ActingEnv(base); e.Profile.Name != "kind" || netfence.Current().Scope != netfence.Loopback {
		t.Fatalf("named, legacy and back: %s, fence %s (isolation broken)", e.Profile.Label(), netfence.Current())
	}
}

func TestStatusLineSessionChoosesTheProfile(t *testing.T) {
	profileWorld(t)
	makeProfile(t, "kind", "http://127.0.0.1:1", nil)
	if err := profile.PinSession("sl-1", "kind"); err != nil {
		t.Fatal(err)
	}

	env := ForSession(EnvFromProcess(), "sl-1")
	if env.Profile.Name != "kind" || env.Session != "sl-1" {
		t.Fatalf("ForSession: %s %q", env.Profile.Label(), env.Session)
	}
}

func TestARefusedProfileCreatesNoProfileDirectory(t *testing.T) {
	profileWorld(t)
	t.Setenv("PARLEY_PROFILE", "gone")
	env := EnvFromProcess()
	logLine(env, "test", "x")
	if _, err := os.Stat(profile.PathsFor("gone").Root); !os.IsNotExist(err) {
		t.Fatalf("a refused profile half-created %s (%v)", profile.PathsFor("gone").Root, err)
	}
}

// TestCleanupActsAsTheProfileIdentity: the namespace-deleting command
// refuses an identity from another installation and never runs the SDK's
// environment ladder (STATEFS_ID_TOKEN_COMMAND would be sh -c).
func TestCleanupActsAsTheProfileIdentity(t *testing.T) {
	home := profileWorld(t)
	paths := makeProfile(t, "kind", "http://127.0.0.1:1", nil)
	writeIdentity(t, paths.DefaultIdentity, "me", "https://prod.example")
	t.Setenv("PARLEY_PROFILE", "kind")
	env := EnvFromProcess()
	if err := CleanupConformance(context.Background(), env, env.Directory, true, io.Discard); !errors.Is(err, ErrIdentityElsewhere) {
		t.Fatalf("cleanup with a prod identity: %v", err)
	}
	if err := WhoAmI(context.Background(), env, io.Discard); !errors.Is(err, ErrIdentityElsewhere) {
		t.Fatalf("whoami with a prod identity: %v", err)
	}

	t.Setenv("PARLEY_PROFILE", "")
	marker := filepath.Join(home, "ran")
	t.Setenv("STATEFS_ID_TOKEN_COMMAND", "touch "+marker)
	t.Setenv("STATEFS_API_KEY", "")
	dir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"no"}`, http.StatusUnauthorized)
	}))
	defer dir.Close()
	key := filepath.Join(home, "legacy-id")
	writeIdentity(t, key, "me", "")
	_ = CleanupConformance(context.Background(), Env{IdentityPath: key, Directory: dir.URL}, dir.URL, true, io.Discard)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("cleanup ran STATEFS_ID_TOKEN_COMMAND from the environment")
	}
}

func TestUpdateCheckReadsParleyReleases(t *testing.T) {
	if ReleaseRepo != "quantumwake/parley" {
		t.Fatalf("ReleaseRepo = %s", ReleaseRepo)
	}

	profileWorld(t)
	dir := t.TempDir()
	fenced := func(allow ...string) Env {
		return Env{DataDir: dir, Profile: Profile{Name: "kind", File: profile.File{Network: profile.Network{Scope: "loopback", AllowHosts: allow}}}}
	}
	bin := filepath.Join(dir, "gh")
	marker := filepath.Join(dir, "ran")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\ntouch "+marker+"\necho v9.9.9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	if v, _ := CheckLatest(context.Background(), fenced(), true); v != "" {
		t.Fatalf("a loopback profile ran the update check: %q", v)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("gh ran under a loopback fence")
	}

	if v, _ := CheckLatest(context.Background(), fenced("api.github.com"), true); v != "9.9.9" {
		t.Fatalf("with api.github.com allowed: %q", v)
	}
}

func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	prev := os.Stderr
	os.Stderr = w
	f()
	os.Stderr = prev
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

// TestABrokenPinIsNeverLegacy is the review's fail-open: a broken pin
// resolves to a refused profile, which never compares equal to legacy, at
// every place a long-lived or hook process re-resolves.
func TestABrokenPinIsNeverLegacy(t *testing.T) {
	home := profileWorld(t)
	base := EnvFromProcess()
	if base.Refused != nil {
		t.Fatal(base.Refused)
	}

	// MCP server (ActingEnv): an empty .parley-profile appears in its cwd.
	cwd, _ := os.Getwd()
	if err := os.WriteFile(filepath.Join(cwd, profile.ProjectFile), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e := ActingEnv(base)
	if e.Refused == nil || e.Profile.Label() == profile.Legacy || netfence.Current().Scope != netfence.Closed {
		t.Fatalf("ActingEnv with a broken pin: %s refused=%v fence=%s", e.Profile.Label(), e.Refused, netfence.Current())
	}
	if _, err := childEnviron(e); err == nil {
		t.Fatal("a refused Env would start a child")
	}
	_ = os.Remove(filepath.Join(cwd, profile.ProjectFile))
	if e := ActingEnv(e); e.Refused != nil || e.Profile.Label() != profile.Legacy {
		t.Fatalf("after the pin is removed: %s %v", e.Profile.Label(), e.Refused)
	}

	// Hook: the process resolves legacy, stdin names a session with an
	// empty pin.
	pin := profile.SessionPinPath("s-1")
	if err := os.MkdirAll(filepath.Dir(pin), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pin, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := daemonSpawn
	daemonSpawn = func(Env, Input) error { t.Fatal("a refused hook started a daemon"); return nil }
	t.Cleanup(func() { daemonSpawn = prev })
	var out bytes.Buffer
	in := `{"session_id":"s-1","hook_event_name":"SessionStart","cwd":"` + home + `"}`
	if err := Handle(context.Background(), EnvFromProcess(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Nothing is sent") {
		t.Fatalf("hook with a broken session pin: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".statefs-ai")); !os.IsNotExist(err) {
		t.Fatal("the refused hook wrote under the legacy data dir")
	}

	// Status line (ForSession).
	if e := ForSession(EnvFromProcess(), "s-1"); e.Refused == nil {
		t.Fatal("ForSession ignored the broken session pin")
	}
}

// TestARefusedHookWritesNothing: no spool row (it would hold the prompt),
// no hook log, no presence file, anywhere.
func TestARefusedHookWritesNothing(t *testing.T) {
	home := profileWorld(t)
	t.Setenv("PARLEY_PROFILE", "gone")
	env := EnvFromProcess()
	var out bytes.Buffer
	in := `{"session_id":"s-9","hook_event_name":"UserPromptSubmit","prompt":"secret text","cwd":"` + home + `"}`
	if err := Handle(context.Background(), env, strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}

	_ = filepath.Walk(home, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), "secret text") {
			t.Errorf("the prompt was written to %s", p)
		}
		return nil
	})
	if entries, _ := os.ReadDir(filepath.Join(profile.Home(), "refused")); len(entries) > 0 {
		t.Fatalf("the refused sink holds %v", entries)
	}
}

// TestAProfileEditedUnderALongLivedProcess: the same label with a changed,
// deleted or newly created profile.json is re-resolved on the next call.
func TestAProfileEditedUnderALongLivedProcess(t *testing.T) {
	profileWorld(t)
	t.Setenv("PARLEY_PROFILE", "kind")
	base := EnvFromProcess()
	if base.Refused == nil {
		t.Fatal("a missing profile was not refused")
	}

	paths := makeProfile(t, "kind", "http://127.0.0.1:1", nil)
	e := ActingEnv(base)
	if e.Refused != nil || e.Directory != "http://127.0.0.1:1" {
		t.Fatalf("a profile created later: %+v", e)
	}

	f, _, _ := profile.Load("kind")
	f.Directory = "http://127.0.0.1:2"
	if err := profile.Save(f); err != nil {
		t.Fatal(err)
	}
	if e = ActingEnv(e); e.Directory != "http://127.0.0.1:2" {
		t.Fatalf("an edited profile kept %s", e.Directory)
	}

	if err := os.RemoveAll(paths.Root); err != nil {
		t.Fatal(err)
	}
	if e = ActingEnv(e); e.Refused == nil {
		t.Fatal("a deleted profile kept being used")
	}
}

func TestCleanupRefusesAnotherDirectory(t *testing.T) {
	profileWorld(t)
	paths := makeProfile(t, "kind", "http://127.0.0.1:1", nil)
	writeIdentity(t, paths.DefaultIdentity, "me", "http://127.0.0.1:1")
	t.Setenv("PARLEY_PROFILE", "kind")
	env := EnvFromProcess()
	if err := CleanupConformance(context.Background(), env, "https://prod.example", true, io.Discard); !errors.Is(err, ErrIdentityElsewhere) {
		t.Fatalf("cleanup --directory prod in a kind profile: %v", err)
	}
}
