package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/scope"
)

// styled makes every command print its terminal form, without colour, for
// one test.
func styled(t *testing.T) {
	t.Helper()
	newPrinter = func(w io.Writer) *termui.Printer { return termui.NewStyled(w, false) }
	t.Cleanup(func() { newPrinter = termui.New })
}

// On a pipe, profile create and profile list print exactly what they
// printed before termui: scripts, agents and the e2e suites read them.
func TestPipedOutputIsUnchanged(t *testing.T) {
	isolatedProfiles(t)
	created := stdoutOf(t, func() error {
		return cmdProfile([]string{"create", "demo", "--directory", "http://127.0.0.1:18477", "--use"})
	})

	home := os.Getenv("PARLEY_HOME")
	want := "created profile demo (" + filepath.Join(home, "profiles", "demo", "profile.json") + ")\n" +
		"directory: http://127.0.0.1:18477\n" +
		"network:   loopback\n" +
		"statefs.ai: off\n" +
		"machine default is now demo\n" +
		"next: parley --profile demo enroll '<enrollment url>'\n"
	if created != want {
		t.Fatalf("profile create on a pipe:\n%s\nwant:\n%s", created, want)
	}

	listed := stdoutOf(t, func() error { return cmdProfile([]string{"list"}) })
	want = "  legacy               any      ~/.statefs-ai, ~/.statefs (the pre-profile layout)\n" +
		"* demo                 loopback http://127.0.0.1:18477\n" +
		"(* chosen by machine default (~/.parley/default): " + filepath.Join(home, "default") + ")\n"
	if listed != want {
		t.Fatalf("profile list on a pipe:\n%s\nwant:\n%s", listed, want)
	}

	if strings.Contains(created+listed, "\x1b[") || strings.Contains(created+listed, "✓") {
		t.Fatal("colour or symbols on a pipe")
	}
}

// On a terminal: a success line, aligned fields, a table with headers,
// and a Next block that names the scope command.
func TestStyledProfileOutput(t *testing.T) {
	isolatedProfiles(t)
	styled(t)
	created := stdoutOf(t, func() error {
		return cmdProfile([]string{"create", "demo", "--directory", "http://127.0.0.1:18477"})
	})

	for _, want := range []string{
		"✓ Created profile demo",
		"  directory:  http://127.0.0.1:18477",
		"  network:    loopback",
		"Next",
		"parley profile use demo",
		"parley --profile demo enroll '<enrollment url>'",
		"parley scope",
	} {
		if !strings.Contains(created, want) {
			t.Fatalf("profile create on a terminal lacks %q:\n%s", want, created)
		}
	}

	listed := stdoutOf(t, func() error { return cmdProfile([]string{"list"}) })
	for _, want := range []string{"Profiles", "PROFILE", "NETWORK", "DIRECTORY", "* legacy", "  demo", "* in use, chosen by"} {
		if !strings.Contains(listed, want) {
			t.Fatalf("profile list on a terminal lacks %q:\n%s", want, listed)
		}
	}

	if strings.Contains(created+listed, "\x1b[") {
		t.Fatal("colour without colour allowed")
	}
}

func TestStyledIdentityList(t *testing.T) {
	_ = pinWorld(t)
	styled(t)
	list := stdoutOf(t, func() error { return cmdIdentity(context.Background(), []string{"list"}) })
	for _, want := range []string{"Identities in profile", "NAME", "USERNAME", "DIRECTORY", "* acts here, chosen by", "identity use <name>"} {
		if !strings.Contains(list, want) {
			t.Fatalf("identity list on a terminal lacks %q:\n%s", want, list)
		}
	}
}

func TestStyledOrgList(t *testing.T) {
	styled(t)
	var out bytes.Buffer
	env := plugin.Env{Tenant: "acme", Profile: plugin.Profile{Name: "sso"}}
	orgTable(termui.NewStyled(&out, false), env, []plugin.Org{
		{Slug: "acme", DisplayName: "Acme", IsAdmin: true},
		{Slug: "globex"},
	})

	for _, want := range []string{"SLUG", "NAME", "ROLE", "* acme    Acme  admin", "  globex", "member", "org use <slug>"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("org list on a terminal lacks %q:\n%s", want, out.String())
		}
	}
}

// scopeWorld is a throwaway parley home and a git repository with a
// subdirectory; the test runs inside the subdirectory.
func scopeWorld(t *testing.T) (repo, sub string) {
	t.Helper()
	isolatedProfiles(t)
	root := t.TempDir()
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}

	repo = filepath.Join(root, "repo")
	sub = filepath.Join(repo, "pkg", "x")
	for _, d := range []string{filepath.Join(repo, ".git"), sub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Chdir(sub)
	return repo, sub
}

// The whole flow a person runs: off for the machine, on for one project
// from a subdirectory of it, see why, and turn it back.
func TestScopeCommands(t *testing.T) {
	repo, sub := scopeWorld(t)

	out := stdoutOf(t, func() error { return cmdScope(nil, os.Stdout) })
	if !strings.Contains(out, "parley: on") || !strings.Contains(out, "built-in default") {
		t.Fatalf("scope with nothing set:\n%s", out)
	}

	out = stdoutOf(t, func() error { return cmdScope([]string{"off"}, os.Stdout) })
	if !strings.Contains(out, "parley is off for this machine") || scope.Machine().On {
		t.Fatalf("scope off:\n%s", out)
	}

	out = stdoutOf(t, func() error { return cmdEnableFeature([]string{"--project"}, true) })
	rule := filepath.Join(repo, scope.ProjectFile)
	if !strings.Contains(out, "parley is on for "+repo) || !strings.Contains(out, rule) {
		t.Fatalf("enable --project:\n%s", out)
	}

	if a := scope.At(sub); !a.On || a.Path != rule {
		t.Fatalf("after enable --project, in a subdirectory: %+v", a)
	}

	out = stdoutOf(t, func() error { return cmdScope(nil, os.Stdout) })
	if !strings.Contains(out, "parley: on") || !strings.Contains(out, "project rule "+rule) || !strings.Contains(out, "machine default: off") {
		t.Fatalf("scope in the project:\n%s", out)
	}

	out = stdoutOf(t, func() error { return cmdEnableFeature([]string{"--project"}, false) })
	if a := scope.At(sub); a.On {
		t.Fatalf("after disable --project: %+v\n%s", a, out)
	}

	out = stdoutOf(t, func() error { return cmdScope([]string{"clear", "--project"}, os.Stdout) })
	if !strings.Contains(out, "removed "+rule) {
		t.Fatalf("clear --project:\n%s", out)
	}

	if a := scope.At(sub); a.On || a.Source != scope.SourceMachine {
		t.Fatalf("after clear, the machine default decides: %+v", a)
	}

	_ = stdoutOf(t, func() error { return cmdScope([]string{"on"}, os.Stdout) })
	if a := scope.At(sub); !a.On || a.Source != scope.SourceBuiltIn {
		t.Fatalf("scope on puts the machine back to the built-in default: %+v", a)
	}
}

func TestScopeArgs(t *testing.T) {
	for _, bad := range [][]string{{"--project"}, {"on", "off"}, {"maybe"}} {
		if _, _, err := scopeArgs(bad); err == nil {
			t.Fatalf("scope %v: no error", bad)
		}
	}

	if err := cmdScope([]string{"clear"}, io.Discard); err == nil {
		t.Fatal("scope clear without --project must say what it needs")
	}

	if err := cmdEnableFeature([]string{"thinking", "--project"}, true); err == nil {
		t.Fatal("enable <name> --project with a name parley does not have must be refused")
	}
}

// `enable <name> --project` writes the feature in the project file at the
// git root. `parley features` then names the project as the switch. A
// machine-wide feature is refused for a project.
func TestEnableAFeatureForAProject(t *testing.T) {
	repo, _ := scopeWorld(t)
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("PARLEY_FEATURES", "")
	os.Unsetenv("PARLEY_FEATURES")

	out := stdoutOf(t, func() error { return cmdEnableFeature([]string{"ste", "--project"}, true) })
	file := filepath.Join(repo, plugin.ProjectFeaturesFile)
	if !strings.Contains(out, "ste is on for this project: "+file) {
		t.Fatalf("enable ste --project:\n%s", out)
	}

	out = stdoutOf(t, func() error { return cmdFeatures(nil) })
	if !strings.Contains(out, "ste") || !strings.Contains(out, "by project") || !strings.Contains(out, "Project file: "+file) {
		t.Fatalf("features in the project:\n%s", out)
	}

	if err := cmdEnableFeature([]string{"doorbell", "--project"}, false); err == nil || !strings.Contains(err.Error(), "whole machine") {
		t.Fatalf("disable doorbell --project: err = %v", err)
	}

	if scope.At(repo).Source == scope.SourceProject {
		t.Fatal("enable <name> --project wrote a scope rule: it must only write the feature")
	}
}

// On a terminal the scope answer says it in words and names the next
// step; the status line is empty where parley is off.
func TestStyledScopeAndStatusLine(t *testing.T) {
	_, _ = scopeWorld(t)
	styled(t)
	if _, err := scope.SetMachine(false); err != nil {
		t.Fatal(err)
	}

	out := stdoutOf(t, func() error { return cmdScope(nil, os.Stdout) })
	for _, want := range []string{"! parley is off here", "decided by:", "machine default", "parley enable --project"} {
		if !strings.Contains(out, want) {
			t.Fatalf("scope on a terminal lacks %q:\n%s", want, out)
		}
	}

	plugin.ScopeAt = scope.For
	t.Cleanup(func() { plugin.ScopeAt = alwaysOn })
	if line := stdoutOf(t, func() error { return cmdStatusLine(nil) }); line != "" {
		t.Fatalf("status line where parley is off: %q", line)
	}
}

// login on a terminal: the organization and the seat as success lines with
// their fields. On a pipe the lines are the ones TestLoginWithOneOrganizationUsesIt
// reads.
func TestStyledLoginOrganization(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme", DisplayName: "Acme", IsAdmin: true}}}
	env := accountsWorld(t, f, "demo")
	styled(t)
	var out bytes.Buffer
	if err := settleOrg(context.Background(), env, "", nil, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"✓ organization: acme, remembered in profile sso (was demo)", "✓ Acting as acct-ana-1 in organization acme", "  directory: ", "  caps:"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("login on a terminal lacks %q:\n%s", want, out.String())
		}
	}
}
