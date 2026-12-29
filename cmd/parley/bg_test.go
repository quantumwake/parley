package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/bg"
	"github.com/quantumwake/parley/pkg/plugin"
	bgseat "github.com/quantumwake/parley/pkg/seat"
)

func bgSays(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := cmdBg(t.Context(), args, &out)
	return out.String(), err
}

func TestWhoMayStartABackgroundAgent(t *testing.T) {
	home := gatesMachine(t)
	start := []string{"start", "--name", "scout", "--channel", "lab"}
	if _, err := bgSays(t, start...); !errors.Is(err, errBgOff) {
		t.Errorf("the feature is off: %v", err)
	}

	t.Setenv("PARLEY_FEATURES", plugin.BackgroundFeature)
	t.Setenv("CLAUDECODE", "1") // a host that names no session
	if _, err := bgSays(t, start...); !errors.Is(err, errBgPerson) {
		t.Errorf("an agent starts one: %v", err)
	}

	a, _ := bgHome().Agent("scout")
	if err := errors.Join(os.MkdirAll(a.Dir, 0o700), a.Plan().Write(bgPlan{Name: "scout"}),
		a.Record().Write(bgseat.Record{State: bgseat.Held, Reason: "woken 20 times"})); err != nil {
		t.Fatal(err)
	}

	if _, err := bgSays(t, "resume", "scout"); !errors.Is(err, errBgPerson) {
		t.Errorf("an agent releases one: %v", err)
	}

	if err := cmdBgRun(t.Context(), []string{"scout"}); !errors.Is(err, errBgPerson) {
		t.Errorf("an agent runs one: %v", err)
	}

	var rec bgseat.Record
	if err := a.Record().Read(&rec); err != nil || rec.State != bgseat.Held {
		t.Errorf("it is released: %+v, %v", rec, err)
	}

	if out, err := bgSays(t, "list"); err != nil || !strings.Contains(out, "held") || !strings.Contains(out, "woken 20 times") {
		t.Errorf("an agent may look: %q, %v", out, err)
	}

	_ = os.Unsetenv("CLAUDECODE")
	t.Setenv("PARLEY_FEATURES", "")
	if err := cmdBgRun(t.Context(), []string{"scout"}); !errors.Is(err, errBgOff) {
		t.Errorf("the feature is off, and one runs: %v", err)
	}

	if !strings.HasPrefix(a.Dir, home) {
		t.Errorf("the folder %s is not in the home of the test", a.Dir)
	}
}

func TestBackgroundAgentThatWasKilled(t *testing.T) {
	gatesMachine(t)
	a, _ := bgHome().Agent("scout")
	// The number of its last run is this test's: it must get no signal.
	if err := errors.Join(os.MkdirAll(a.Dir, 0o700), a.Plan().Write(bgPlan{Name: "scout", Channels: []bg.Channel{{Name: "lab"}}, From: []string{"acct-me", "acct-bo"}}),
		a.PID().Write(os.Getpid()), a.Record().Write(bgseat.Record{State: bgseat.Working})); err != nil {
		t.Fatal(err)
	}

	if out, err := bgSays(t, "list"); err != nil || !strings.Contains(out, "stopped") || !strings.Contains(out, "woken by: acct-me, acct-bo") {
		t.Errorf("%q, %v", out, err)
	}

	if out, err := bgSays(t, "stop", "scout"); err != nil || !strings.Contains(out, "does not run") {
		t.Errorf("%q, %v", out, err)
	}
}

func TestBackgroundAgentUsage(t *testing.T) {
	gatesMachine(t)
	for _, args := range [][]string{nil, {"list", "x"}, {"stop"}, {"other", "x"}, {"stop", "nobody"}, {"logs", "../x"},
		{"start", "--name", "scout"}, {"start", "--name", "scout", "--channel", "lab", "--from", "acme.slack-gateway-acme"}, {"start", "--channel", "lab"}} {
		if out, err := bgSays(t, args...); err == nil {
			t.Errorf("parley bg %v: %q", args, out)
		}
	}

	if out, err := bgSays(t, "list"); err != nil || !strings.Contains(out, "no background agents") {
		t.Errorf("%q, %v", out, err)
	}
}

func TestTheLogOfAnAgentCannotDriveTheTerminal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, []byte("one\n\x1b]0;x\x07two\u009b31m\nthree\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := tailOf(path, 0, 2); got != "]0;xtwo31m\nthree\n" {
		t.Errorf("%q", got)
	}
}

func TestNewUUID(t *testing.T) {
	if id := newUUID(); !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(id) || id == newUUID() {
		t.Error(id)
	}
}

func TestWhoIsInTheListOfAnAgent(t *testing.T) {
	home := gatesMachine(t)
	t.Setenv("PARLEY_FEATURES", plugin.BackgroundFeature)
	t.Setenv("STATEFS_AI_STORE", "file:"+filepath.Join(home, "store"))
	t.Setenv("STATEFS_AI_DATA", filepath.Join(home, "data"))
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(home, "config.json"))
	t.Setenv("STATEFS_KEY_FILE", filepath.Join(home, "no-key"))
	start := []string{"start", "--name", "scout", "--channel", "lab"}
	for name, why := range map[string]string{"acme.slack-gateway-acme": "is a Slack gateway", "@bo": "is not the name of an identity"} {
		if _, err := bgSays(t, append(start, "--from", name)...); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("--from %s: %v", name, err)
		}
	}

	// With no identity of the user, nobody is known who could wake it.
	if _, err := bgSays(t, start...); err == nil || !strings.Contains(err.Error(), "no identity of yours can wake the agent") {
		t.Errorf("no identity: %v", err)
	}

	if all, err := bgHome().Agents(); err != nil || len(all) != 0 {
		t.Errorf("a refused start left %v, %v", all, err)
	}
}

// A run that has just begun has the lock, and the file still has the number of
// the run before, which another process can have by now.
func TestStopSignalsOnlyTheAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("background agents do not run there")
	}

	gatesMachine(t)
	a, _ := bgHome().Agent("scout")
	release, err := bgHome().Claim(a)
	if err != nil {
		t.Fatal(err)
	}

	defer release()
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}

	ended := make(chan error, 1)
	go func() { ended <- other.Wait() }()
	defer func() { _ = other.Process.Kill() }()
	if err := errors.Join(a.Plan().Write(bgPlan{Name: "scout"}), a.PID().Write(other.Process.Pid)); err != nil {
		t.Fatal(err)
	}

	if out, err := bgSays(t, "stop", "scout"); err == nil || !strings.Contains(err.Error(), "is starting") {
		t.Errorf("%q, %v", out, err)
	}

	select {
	case err := <-ended:
		t.Fatalf("the other process got the signal: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}
