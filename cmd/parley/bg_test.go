package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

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
