package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/plugin"
)

// keypairWorld is a throwaway HOME with a loopback keypair profile
// "local-kind" at a fake directory whose acting tokens say kind agent in
// tenant demo, with alice enrolled as its default and bot as a named
// identity. Nothing outside t.TempDir() is read or written. No session id
// from the process running the tests leaks in: each test that wants a
// session sets one.
func keypairWorld(t *testing.T, profileArgs ...string) (plugin.Env, *enroll.FakeDirectory) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PARLEY_HOME", filepath.Join(home, "parley-home"))
	for _, k := range []string{"STATEFS_DIRECTORY", "STATEFS_KEY_FILE", "STATEFS_TENANT", "STATEFS_AI_CONFIG", "STATEFS_AI_DATA", "STATEFS_AI_APP", "STATEFS_AI_STORE", "PARLEY_PROFILE", "PARLEY_SESSION", "PARLEY_IDENTITY", "CLAUDE_SESSION_ID",
		"CLAUDE_CODE_SESSION_ID", "GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "ANTIGRAVITY_SOURCE_METADATA"} {
		t.Setenv(k, "")
	}

	// The working directory is one with no .parley-identity in it.
	t.Chdir(t.TempDir())
	prev := netfence.Current()
	t.Cleanup(func() { netfence.Set(prev) })

	dir := enroll.NewFakeDirectory()
	t.Cleanup(dir.Close)
	dir.ActingClaims = map[string]any{"kind": "agent", "tenant": "demo", "caps": []string{"read", "write"}}
	if err := cmdProfile(append([]string{"create", "local-kind", "--directory", dir.URL(), "--tenant", "demo", "--network", "loopback"}, profileArgs...)); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PARLEY_PROFILE", "local-kind")
	ctx := context.Background()
	if err := cmdEnroll(ctx, []string{dir.EnrollURL("alice")}); err != nil {
		t.Fatalf("enroll alice: %v", err)
	}

	if err := cmdEnroll(ctx, []string{dir.EnrollURL("bot"), "--name", "bot"}); err != nil {
		t.Fatalf("enroll bot: %v", err)
	}

	return plugin.EnvFromProcess(), dir
}

// runWhoami is `parley whoami` with flags (name to value) as given on the
// command line: none, or --identity, --directory, --tenant.
func runWhoami(t *testing.T, env plugin.Env, flags ...string) string {
	t.Helper()
	set := map[string]bool{}
	directory, path, tenant := env.Directory, env.IdentityPath, env.Tenant
	for i := 0; i+1 < len(flags); i += 2 {
		set[flags[i]] = true
		switch flags[i] {
		case "directory":
			directory = flags[i+1]
		case "identity":
			path = flags[i+1]
		case "tenant":
			tenant = flags[i+1]
		}
	}

	c, err := whoamiEnv(env, set, directory, path, tenant)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := whoami(context.Background(), c, &out); err != nil {
		t.Fatalf("whoami: %v", err)
	}

	return out.String()
}

func wantLines(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("whoami is missing %q in:\n%s", w, out)
		}
	}
}

// A keypair profile: the six lines scripts read come first, unchanged;
// then the identity's type; then how to list and switch.
func TestWhoamiKeypairSaysTypeAndHowToSwitch(t *testing.T) {
	env, dir := keypairWorld(t)
	out := runWhoami(t, env)
	t.Logf("keypair whoami:\n%s", out)

	head := strings.Join(strings.Split(out, "\n")[:6], "\n")
	wantHead := "identity: alice\nfile: " + env.IdentityPath + "\ndirectory: " + dir.URL() + "\nexchange: ok\ncaps: read,write\nadmin: false"
	if head != wantHead {
		t.Fatalf("the first six lines changed:\n%s\nwant:\n%s", head, wantHead)
	}

	wantLines(t, out,
		"\nkind: agent\n",
		"\ntenant: demo\n",
		"\nprofile: local-kind (chosen by PARLEY_PROFILE)\n",
		"\nauth: keypair (identity default: an enrolled key file, parley enroll)\n",
		"other identities:  parley identity list               (2 identities in this profile; * marks the one in use)",
		"switch identity:   parley identity use <name>",
		"other profiles:    parley profile list                (2 profiles on this machine; * marks the one in use)",
		"switch profile:    parley profile use <name>",
	)

	wantLines(t, out, "\nidentity chosen by: the profile's default (no pin applies here)\n")
	if strings.Contains(out, "org list") {
		t.Fatalf("an unpinned keypair profile said more than it should:\n%s", out)
	}
}

// whoami acts as the pinned identity, as every command does, and says
// which pin chose it and what the profile's default is.
func TestWhoamiActsAsThePin(t *testing.T) {
	env, _ := keypairWorld(t)
	t.Setenv("PARLEY_IDENTITY", "bot")
	out := runWhoami(t, env)
	wantLines(t, out, "identity: bot\n", "auth: keypair (identity bot: an enrolled key file, parley enroll)\n",
		"\nidentity chosen by: PARLEY_IDENTITY; the profile's default is default\n")

	// An explicit --identity beats the pin, and says so.
	out = runWhoami(t, env, "identity", "default")
	wantLines(t, out, "identity: alice\n", "\nidentity chosen by: --identity/--directory (no pin is read when a flag names the identity)\n")
	if strings.Contains(out, "PARLEY_IDENTITY") {
		t.Fatalf("whoami --identity default named the pin it did not use:\n%s", out)
	}
}

// The session pin and the project pin, in that order; --tenant alone
// keeps the pin.
func TestWhoamiSessionPinBeatsProjectPin(t *testing.T) {
	env, _ := keypairWorld(t)
	if err := os.WriteFile(".parley-identity", []byte("bot\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out := runWhoami(t, env, "tenant", "demo")
	wantLines(t, out, "identity: bot\n", "\nidentity chosen by: project pin (.parley-identity); the profile's default is default\n")

	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-whoami")
	if err := plugin.PinSessionIdentity(env, "sess-whoami", "default"); err != nil {
		t.Fatal(err)
	}

	out = runWhoami(t, env)
	wantLines(t, out, "identity: alice\n", "\nidentity chosen by: session pin\n")
}

// An oidc profile: the account, its organization and kind; the hints are
// the organization commands, not identity files it does not have.
func TestWhoamiOIDCSaysAccountAndOrganization(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme", IsAdmin: true}}}
	env := accountsWorld(t, f, "acme")
	out := runWhoami(t, env)
	t.Logf("oidc whoami:\n%s", out)

	wantLines(t, out,
		"identity: acct-ana-1\nauth: oidc (",
		"\nexchange: ok\ncaps: read,write,own\nadmin: false\n",
		"\nkind: person\n",
		"\norganization: acme\n",
		"\naccount: subject subject-1 at the identity provider\n",
		"\nprofile: sso (chosen by PARLEY_PROFILE)\n",
		"organizations:     parley org list",
		"switch org:        parley org use <slug>",
		"another account:   parley logout, then parley login",
		"switch profile:    parley profile use <name>",
	)

	if strings.Contains(out, "identity list") || strings.Contains(out, "identity use") {
		t.Fatalf("an oidc profile was pointed at identity files:\n%s", out)
	}
}

// --profile chose the profile: a plain command would not, so the hints
// that act inside the profile repeat it.
func TestWhoamiHintsRepeatProfileFlag(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}}}
	self := accountsWorld(t, f, "acme").Self
	t.Setenv("PARLEY_PROFILE", "")
	plugin.SetProfileFlag("sso")
	t.Cleanup(func() { plugin.SetProfileFlag("") })

	env := plugin.EnvFromProcess()
	env.Self = self
	out := runWhoami(t, env)
	wantLines(t, out, "profile: sso (chosen by --profile)", "parley --profile sso org list", "parley --profile sso org use <slug>")
}

// Every command the hints name is one parley has: each appears in the
// help text, so a renamed command cannot leave whoami pointing at nothing.
func TestWhoamiHintsNameRealCommands(t *testing.T) {
	keypair, _ := keypairWorld(t)
	var cmds []string
	cmds = append(cmds, hintCommands(runWhoami(t, keypair))...)

	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}}}
	cmds = append(cmds, hintCommands(runWhoami(t, accountsWorld(t, f, "acme")))...)
	if len(cmds) < 10 {
		t.Fatalf("found only %d hint commands: %q", len(cmds), cmds)
	}

	help := usageText()
	for _, c := range cmds {
		if !strings.Contains(help, c) {
			t.Errorf("whoami names %q, which the help text does not", c)
		}
	}
}

// hintCommands reads the commands out of whoami's hint block: after the
// label, up to the first parenthesis, split on ", then ".
func hintCommands(out string) []string {
	_, block, _ := strings.Cut(out, "\n\n")
	var cmds []string
	for _, line := range strings.Split(strings.TrimSpace(block), "\n") {
		_, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}

		rest, _, _ = strings.Cut(rest, "(")
		for _, c := range strings.Split(rest, ", then ") {
			c = strings.TrimSpace(c)
			if strings.HasSuffix(c, " whoami") {
				c = strings.TrimSuffix(c, " whoami") + " ..."
			}
			cmds = append(cmds, c)
		}
	}

	return cmds
}
