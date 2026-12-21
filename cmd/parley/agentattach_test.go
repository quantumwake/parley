package main

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// attachWorld is agentWorld with agents: two of the person's own, one of
// somebody else, and one seat that is tied to nobody.
func attachWorld(t *testing.T) (plugin.Env, *agentDirectory) {
	env, d := agentWorld(t)
	d.keys = []map[string]any{key("key-1", "read", "write", "own"), key("key-2", "read", "write", "own")}
	d.seats = []map[string]any{seat("bot-1", "agent", "acct-ana-1", "inv-9"), seat("bot-2", "agent", "acct-ana-1", "inv-8"),
		seat("ci-9", "agent", "acct-bo-1", "inv-7"), seat("new-seat", "agent", "", "")}
	return env, d
}

func attach(t *testing.T, env plugin.Env, p *prompt, args ...string) (said string, err error) {
	t.Helper()
	var out bytes.Buffer
	said = captureStdout(t, func() { err = agentAttach(context.Background(), env, args, p, &out) })
	return said + out.String(), err
}

func TestAgentAttach(t *testing.T) {
	env, d := attachWorld(t)
	d.keys[1] = key("key-2", "write", "read") // the narrowest counts
	said, err := attach(t, env, nil, "bot-1", "--use")
	if err != nil {
		t.Fatal(err)
	}

	if len(d.keyFor) != 1 || d.keyFor[0]["username"] != "bot-1" || !slices.Equal(d.keyFor[0]["caps"].([]any), []any{"read", "write"}) {
		t.Errorf("asked for %v", d.keyFor)
	}

	if len(d.minted) != 0 || d.enrolls.Enrolled != 1 || strings.Contains(d.bearers[0], d.idToken) {
		t.Errorf("minted %v, enrolled %d", d.minted, d.enrolls.Enrolled)
	}

	f, paths, err := profile.Load("bot-1")
	if err != nil || f.UsesOIDC() || f.Directory != env.Directory || f.Tenant != "acme" {
		t.Fatalf("the profile: %+v, %v", f, err)
	}

	if key, err := os.ReadFile(paths.IdentityPath(f)); err != nil || !strings.Contains(string(key), `"bot-1"`) {
		t.Errorf("the key: %v", err)
	}

	pin, _ := os.ReadFile(profile.DefaultPinPath())
	if strings.TrimSpace(string(pin)) != "bot-1" || strings.Contains(said, d.tokens[0]) || !strings.Contains(said, "its own key of bot-1 (read,write)") {
		t.Errorf("default %s; said:\n%s", pin, said)
	}

	// The machine has a key now. A second run makes no other one.
	plugin.SetProfileFlag("")
	if said, err = attach(t, env, nil, "bot-1"); err != nil || len(d.keyFor) != 1 || !strings.Contains(said, "already, in profile bot-1") {
		t.Errorf("again: %v, asked %d times:\n%s", err, len(d.keyFor), said)
	}

	if _, err = attach(t, env, nil, "bot-1", "--as", "other"); err == nil || !strings.Contains(err.Error(), "already, in profile bot-1") {
		t.Errorf("under another name: %v", err)
	}
}

// With no name the person chooses, among their own agents only.
func TestAgentAttachAsksWhichOne(t *testing.T) {
	env, d := attachWorld(t)
	p := answers("2\n")
	if _, err := attach(t, env, p, "--as", "here"); err != nil {
		t.Fatal(err)
	}

	asked := p.out.(*bytes.Buffer).String()
	if d.keyFor[0]["username"] != "bot-2" || strings.Contains(asked, "ci-9") || strings.Contains(asked, "new-seat") {
		t.Errorf("took %v of:\n%s", d.keyFor, asked)
	}

	if f, _, err := profile.Load("here"); err != nil || f.UsesOIDC() {
		t.Errorf("the profile: %v", err)
	}
}

func TestAgentAttachRefusesFirst(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		caps []string
		mut  func(d *agentDirectory, env *plugin.Env)
		want string
	}{
		"nobody to ask":             {want: "needs the name"},
		"two names":                 {args: []string{"a", "b"}, want: "unexpected"},
		"no such agent":             {args: []string{"bot"}, want: "has no agent bot"},
		"an agent of somebody else": {args: []string{"ci-9"}, want: "tied to acct-bo-1"},
		"a profile that exists":     {args: []string{"bot-1", "--as", "sso"}, want: "already has a profile sso"},
		"a path":                    {args: []string{"bot-1", "--as", "../x"}, want: "profile name"},
		"manage":                    {args: []string{"bot-1", "--caps", "manage"}, want: `cannot hold "manage"`},
		"keys with other rights":    {args: []string{"bot-1"}, caps: []string{"manage"}, want: "with --caps"},
		"no agents of their own":    {mut: func(d *agentDirectory, _ *plugin.Env) { d.seats = d.seats[2:] }, want: "no agents in acme yet"},
		"no organization":           {args: []string{"bot-1"}, mut: func(_ *agentDirectory, env *plugin.Env) { env.Tenant = "" }, want: "no organization yet"},
	} {
		t.Run(name, func(t *testing.T) {
			env, d := attachWorld(t)
			if c.caps != nil {
				d.keys[0] = key("key-1", c.caps...)
			}

			if c.mut != nil {
				c.mut(d, &env)
			}

			_, err := attach(t, env, nil, c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}

			if len(d.keyFor) != 0 || !slices.Equal(profile.List(), []string{"sso"}) {
				t.Errorf("asked for %v, profiles %v", d.keyFor, profile.List())
			}
		})
	}
}

// A seat that nobody has a key of gets the rights of a new agent.
func TestAgentAttachTakesANewSeat(t *testing.T) {
	env, d := attachWorld(t)
	d.keys = nil
	said, err := attach(t, env, nil, "new-seat")
	if err != nil || len(d.keyFor[0]["caps"].([]any)) != 3 || !strings.Contains(said, "has no key at this time. The new one may read, write, own") {
		t.Errorf("%v, %v\n%s", err, d.keyFor, said)
	}
}

// What fails leaves no profile and no live token, and can be run again.
func TestAgentAttachThatFailsCanBeRunAgain(t *testing.T) {
	env, d := attachWorld(t)
	d.refuse = func(w http.ResponseWriter) {
		writeCode(w, http.StatusForbidden, "identity_provider_session", "this seat already holds credentials")
	}
	if _, err := attach(t, env, nil, "bot-1"); err == nil || !strings.Contains(err.Error(), "already holds credentials") || !strings.Contains(err.Error(), "enrollment URL") {
		t.Errorf("a refusal: %v", err)
	}

	d.refuse, d.dead = nil, true
	if _, err := attach(t, env, nil, "bot-1"); err == nil || !strings.Contains(err.Error(), "put aside") || strings.Contains(err.Error(), d.tokens[0]) {
		t.Errorf("a token that cannot be redeemed: %v", err)
	}

	if !slices.Equal(d.revoked, d.tokens) || !slices.Equal(profile.List(), []string{"sso"}) {
		t.Errorf("ended %v of %v; profiles %v", d.revoked, d.tokens, profile.List())
	}

	plugin.SetProfileFlag("")
	d.dead, d.lost = false, true
	if _, err := attach(t, env, nil, "bot-1"); err == nil || !strings.Contains(err.Error(), "one more key at the directory now (new-3)") || !slices.Equal(profile.List(), []string{"sso"}) {
		t.Errorf("a lost answer: %v; profiles %v", err, profile.List())
	}

	plugin.SetProfileFlag("")
	d.lost = false
	if _, err := attach(t, env, nil, "bot-1"); err != nil {
		t.Errorf("again: %v", err)
	}
}

// A person who just signed up names their organization on the way to the agent.
func TestAnAgentOfANewAccountMakesTheOrganization(t *testing.T) {
	env, d := agentWorld(t)
	d.orgs = nil
	env.Tenant = ""
	f, _, _ := profile.Load("sso")
	f.Tenant = ""
	if err := profile.Save(f); err != nil {
		t.Fatal(err)
	}

	for name, c := range map[string]struct {
		p    *prompt
		host string
	}{"nobody to ask": {}, "an agent session": {p: answers("Mine\n"), host: "1"}} {
		t.Setenv("CLAUDECODE", c.host)
		if got, err := orgForAgent(context.Background(), env, c.p, &bytes.Buffer{}); err != nil || got.Tenant != "" || len(d.orgs) != 0 {
			t.Errorf("%s: %v, %v", name, d.orgs, err)
		}
	}

	t.Setenv("CLAUDECODE", "")
	got, err := orgForAgent(context.Background(), env, answers("\nAcme\n"), &bytes.Buffer{})
	if err != nil || got.Tenant != "acme-a1b2c3" || profileTenant(t) != "acme-a1b2c3" {
		t.Errorf("acts in %q, %v", got.Tenant, err)
	}

	// An organization that is there is the person's to choose.
	if _, err = orgForAgent(context.Background(), env, nil, &bytes.Buffer{}); err != nil || len(d.orgs) != 1 {
		t.Errorf("%v, %v", d.orgs, err)
	}
}

// A key that was left in a folder without a profile is not the agent's.
func TestAgentAttachLeavesAnOldKeyAlone(t *testing.T) {
	env, d := attachWorld(t)
	path := profile.PathsFor("bot-1").IdentityPath(profile.File{})
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	for what, run := range map[string]func() error{
		"attach": func() error { _, err := attach(t, env, nil, "bot-1"); return err },
		"create": func() error { return agentCreate(context.Background(), env, []string{"bot-1"}, nil, &bytes.Buffer{}) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "already has a profile bot-1 (") || len(d.tokens) != 0 || !slices.Equal(profile.List(), []string{"sso"}) {
			t.Errorf("%s: %v; %d tokens, profiles %v", what, err, len(d.tokens), profile.List())
		}
	}

	if holdsKey("bot-1", "bot-1") {
		t.Error("the old key counts as the agent's")
	}
}

// A key that the directory refuses does not become the machine's default.
func TestAgentAttachChecksTheKeyThatIsHere(t *testing.T) {
	env, d := attachWorld(t)
	if _, err := attach(t, env, nil, "bot-1"); err != nil {
		t.Fatal(err)
	}

	plugin.SetProfileFlag("")
	d.revokedKeys = true
	_, err := attach(t, env, nil, "bot-1", "--use")
	pin, _ := os.ReadFile(profile.DefaultPinPath())
	if err == nil || !strings.Contains(err.Error(), "does not work") || !strings.Contains(err.Error(), "parley profile remove bot-1") || strings.TrimSpace(string(pin)) == "bot-1" {
		t.Errorf("%v; default %s", err, pin)
	}
}
