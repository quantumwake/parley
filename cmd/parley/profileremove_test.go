package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

func TestProfileRemoveAsksFirst(t *testing.T) {
	isolatedProfiles(t)
	for _, n := range []string{"home", "old"} {
		if err := profile.Create(profile.File{Name: n, Directory: "https://directory.example.com"}); err != nil {
			t.Fatal(err)
		}
	}

	if err := profile.UseDefault("home"); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name string
		args []string
		p    *prompt
		want string
	}{
		{"no terminal", []string{"old"}, nil, "--yes"},
		{"another name typed", []string{"old"}, answers("new\nhome\n\n"), "nothing changed"},
		{"the one in use", []string{"home", "--yes"}, nil, "Choose another profile first"},
		{"no name", nil, nil, "needs one name"},
	} {
		if err := profileRemove(c.args, c.p, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}

	if got := profile.List(); !slices.Equal(got, []string{"home", "old"}) {
		t.Fatalf("a refusal changed something: %v", got)
	}

	var out bytes.Buffer
	if err := profileRemove([]string{"old"}, answers("old\n"), &out); err != nil || !strings.Contains(out.String(), profile.RemovedDir()) {
		t.Fatalf("%v\n%s", err, out.String())
	}

	if got := profile.List(); !slices.Equal(got, []string{"home"}) {
		t.Fatalf("profiles after: %v", got)
	}
}

// The enrollment URL is a secret, so the TUI gives it in the environment,
// which other users of the machine cannot read.
func TestEnrollTakesTheURLFromTheEnvironment(t *testing.T) {
	t.Setenv(enrollURLEnv, "https://directory.example.com/enroll#en_abc")
	if got := enrollArgs(nil); !slices.Equal(got, []string{"https://directory.example.com/enroll#en_abc"}) {
		t.Errorf("no argument: %v", got)
	}

	if got := enrollArgs([]string{"en_given"}); !slices.Equal(got, []string{"en_given"}) {
		t.Errorf("an argument wins: %v", got)
	}

	t.Setenv(enrollURLEnv, "")
	if got := enrollArgs(nil); len(got) != 0 {
		t.Errorf("neither: %v", got)
	}
}

// The command reaches its code, by both names.
func TestProfileRemoveIsACommand(t *testing.T) {
	isolatedProfiles(t)
	for _, sub := range []string{"remove", "rm"} {
		if err := cmdProfile([]string{sub}); err == nil || !strings.Contains(err.Error(), "needs one name") {
			t.Errorf("%s: %v", sub, err)
		}
	}
}

// The TUI's process stays with its profile when the machine's default moves,
// so a sign-out there is never another profile's.
func TestTheTUIProcessStaysWithItsProfile(t *testing.T) {
	isolatedProfiles(t)
	t.Cleanup(func() { plugin.SetProfileFlag("") })
	t.Chdir(t.TempDir())
	for _, n := range []string{"alpha", "delta"} {
		if err := profile.Create(profile.File{Name: n, Directory: "https://directory.example.com"}); err != nil {
			t.Fatal(err)
		}
	}

	// No profile chosen yet: nothing to stay with, then the first one chosen.
	plugin.SetProfileFlag("")
	_, acct, _ := tuiParts()
	for _, next := range []string{"delta", "alpha"} {
		if err := profile.UseDefault(next); err != nil {
			t.Fatal(err)
		}

		if got := acct.Reload().Profile.Label(); got != "delta" {
			t.Fatalf("with %s as the default the TUI acts as %s", next, got)
		}

		if got := plugin.EnvFromProcess().Profile.Label(); got != "delta" {
			t.Fatalf("the ACCOUNT screen acts as %s", got)
		}
	}

	// Started with a profile, it stays from the first moment.
	plugin.SetProfileFlag("")
	if env, _, _ := tuiParts(); env.Profile.Label() != "alpha" {
		t.Fatalf("it starts as %s", env.Profile.Label())
	}

	if err := profile.UseDefault("delta"); err != nil {
		t.Fatal(err)
	}

	if got := plugin.EnvFromProcess().Profile.Label(); got != "alpha" {
		t.Fatalf("after the default moved it acts as %s", got)
	}
}
