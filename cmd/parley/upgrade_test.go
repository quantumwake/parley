package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/plugin"
)

// upgradeCmdWorld is a temp HOME at build 0.3.105 with a fake release
// server answering v0.3.106 and a stub for the detached refresh. It
// answers the env, the server's hit counter, and the spawn counter.
func upgradeCmdWorld(t *testing.T) (plugin.Env, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	isolatedProfiles(t)
	t.Setenv("PARLEY_FEATURES", "")
	os.Unsetenv("PARLEY_FEATURES")
	t.Setenv(plugin.UpgradeOptOutEnv, "")
	t.Setenv("PARLEY_WRAPPER_PROBE", "")
	t.Setenv("CLAUDE_PLUGIN_ROOT", "")

	prevVersion := version
	version = "0.3.105\n"
	t.Cleanup(func() { version = prevVersion })

	var hits, spawned atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"tag_name":"v0.3.106","draft":false,"prerelease":false}`))
	}))
	t.Cleanup(ts.Close)

	prevAPI, prevSpawn := plugin.ReleaseAPI, plugin.UpgradeSpawn
	plugin.ReleaseAPI = ts.URL + "/repos/quantumwake/parley/releases/latest"
	plugin.UpgradeSpawn = func(plugin.Env) error { spawned.Add(1); return nil }
	t.Cleanup(func() { plugin.ReleaseAPI, plugin.UpgradeSpawn = prevAPI, prevSpawn })

	return plugin.EnvFromProcess(), &hits, &spawned
}

func writeLatest(t *testing.T, env plugin.Env, latest string, age time.Duration) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"latest": latest, "fetched_ms": time.Now().Add(-age).UnixMilli()})
	if err := os.MkdirAll(env.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(env.DataDir, "latest.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// captureOutput runs f with stdout and stderr each sent to a pipe.
func captureOutput(t *testing.T, f func() error) (string, string) {
	t.Helper()
	or, ow, _ := os.Pipe()
	er, ew, _ := os.Pipe()
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = ow, ew
	err := f()
	os.Stdout, os.Stderr = stdout, stderr
	_ = ow.Close()
	_ = ew.Close()
	out, _ := io.ReadAll(or)
	errOut, _ := io.ReadAll(er)
	if err != nil {
		t.Fatal(err)
	}

	return string(out), string(errOut)
}

// `parley version` runs inside hooks (the plugin wrapper probes it), so it
// prints the cached notice on stderr, keeps stdout to one line, and leaves
// the stale cache to a detached refresh rather than asking itself.
func TestVersionNoticeComesFromTheCache(t *testing.T) {
	env, hits, spawned := upgradeCmdWorld(t)
	writeLatest(t, env, "0.3.106", 48*time.Hour)

	out, errOut := captureOutput(t, func() error { return cmdVersion(context.Background(), nil) })
	if out != "parley 0.3.105\n" {
		t.Fatalf("stdout = %q: the wrapper reads its second field", out)
	}

	if !strings.Contains(errOut, "parley 0.3.106 is available (this is 0.3.105). To upgrade, download it from https://github.com/quantumwake/parley/releases/tag/v0.3.106.") {
		t.Fatalf("stderr = %q", errOut)
	}

	if hits.Load() != 0 || spawned.Load() != 1 {
		t.Fatalf("hits=%d spawned=%d, want 0 and 1", hits.Load(), spawned.Load())
	}
}

// A wrapper probe asks for the version and starts nothing.
func TestVersionProbeStartsNoRefresh(t *testing.T) {
	env, _, spawned := upgradeCmdWorld(t)
	writeLatest(t, env, "0.3.105", 48*time.Hour)
	t.Setenv("PARLEY_WRAPPER_PROBE", "1")

	captureOutput(t, func() error { return cmdVersion(context.Background(), nil) })
	if spawned.Load() != 0 {
		t.Fatal("a wrapper probe started the refresh")
	}
}

// `parley version --check` is a person asking now: it reads the release
// list whatever the cache says, and names the step.
func TestVersionCheckAsksNow(t *testing.T) {
	env, hits, _ := upgradeCmdWorld(t)
	writeLatest(t, env, "0.3.105", 0)

	_, errOut := captureOutput(t, func() error { return cmdVersion(context.Background(), []string{"--check"}) })
	if hits.Load() != 1 || !strings.Contains(errOut, "update available: 0.3.106. To upgrade, ") {
		t.Fatalf("hits=%d stderr=%q", hits.Load(), errOut)
	}
}

// `parley status` is run by hand, so it refreshes a stale cache inline.
func TestStatusRefreshesAndNames(t *testing.T) {
	env, hits, _ := upgradeCmdWorld(t)

	out, _ := captureOutput(t, func() error { statusUpgrade(context.Background(), env, os.Stdout); return nil })
	if hits.Load() != 1 || !strings.HasPrefix(out, "upgrade:    parley 0.3.106 is available") {
		t.Fatalf("hits=%d stdout=%q", hits.Load(), out)
	}

	// Fresh now: a second status asks nothing.
	captureOutput(t, func() error { statusUpgrade(context.Background(), env, os.Stdout); return nil })
	if hits.Load() != 1 {
		t.Fatalf("hits=%d after a fresh cache", hits.Load())
	}
}

// `parley disable upgrade-check` silences status and version alike.
func TestDisabledUpgradeCheckIsSilent(t *testing.T) {
	env, hits, spawned := upgradeCmdWorld(t)
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	writeLatest(t, env, "0.3.106", 48*time.Hour)
	if _, err := plugin.SetFeature(plugin.UpgradeFeature, false); err != nil {
		t.Fatal(err)
	}

	env = plugin.EnvFromProcess()
	out, _ := captureOutput(t, func() error { statusUpgrade(context.Background(), env, os.Stdout); return nil })
	_, errOut := captureOutput(t, func() error { return cmdVersion(context.Background(), nil) })
	if out != "" || strings.Contains(errOut, "available") || hits.Load() != 0 || spawned.Load() != 0 {
		t.Fatalf("disabled but: status=%q version=%q hits=%d spawned=%d", out, errOut, hits.Load(), spawned.Load())
	}
}
