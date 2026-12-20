package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// agentDirectory is a directory with accounts that lets the signed-in person
// mint an agent's invitation, and enrolls for real (the proof is checked).
type agentDirectory struct {
	*fakeAccounts
	enrolls *enroll.FakeDirectory
	refuse  func(w http.ResponseWriter) // the answer to a mint, instead of an invitation
	dead    bool                        // the invitation cannot be redeemed
	minted  []map[string]any
	bearers []string
	tokens  []string
}

func (d *agentDirectory) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/tenant/invitations":
		if d.refuse != nil {
			d.refuse(w)
			return
		}

		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		ttl := time.Minute
		if d.dead {
			ttl = -time.Minute
		}

		token := d.enrolls.MintInvitation(body["name_prefix"].(string), ttl)
		d.minted, d.bearers, d.tokens = append(d.minted, body), append(d.bearers, r.Header.Get("Authorization")), append(d.tokens, token)
		writeJSONAnswer(w, http.StatusOK, map[string]any{"token": token, "enroll_url": "https://elsewhere.example/enroll#" + token})
	case "/auth/enroll":
		d.enrolls.Server.Config.Handler.ServeHTTP(w, r)
	case "/auth/token":
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		r.Body = readCloser{bytes.NewReader(buf.Bytes())}
		if bytes.Contains(buf.Bytes(), []byte(`"assertion"`)) {
			d.enrolls.Server.Config.Handler.ServeHTTP(w, r)
			return
		}

		d.fakeAccounts.ServeHTTP(w, r)
	default:
		d.fakeAccounts.ServeHTTP(w, r)
	}
}

type readCloser struct{ *bytes.Reader }

func (readCloser) Close() error { return nil }

// agentWorld is a person signed in to the profile "sso", admin of acme, in
// their own terminal.
func agentWorld(t *testing.T) (plugin.Env, *agentDirectory) {
	t.Helper()
	for _, k := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "ANTIGRAVITY_SOURCE_METADATA"} {
		t.Setenv(k, "")
	}

	d := &agentDirectory{fakeAccounts: &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme", IsAdmin: true}}}, enrolls: enroll.NewFakeDirectory()}
	t.Cleanup(d.enrolls.Close)
	t.Cleanup(func() { plugin.SetProfileFlag(""); plugin.SetActAs(plugin.ActAs{}) })
	return accountsWorldAt(t, d.fakeAccounts, d, "acme"), d
}

func TestAgentCreate(t *testing.T) {
	env, d := agentWorld(t)
	var out bytes.Buffer
	said := captureStdout(t, func() {
		if err := agentCreate(context.Background(), env, []string{"build-bot"}, &out); err != nil {
			t.Fatal(err)
		}
	}) + out.String()

	if len(d.minted) != 1 {
		t.Fatalf("minted %v", d.minted)
	}

	want := map[string]any{"kind": "agent", "name_prefix": "build-bot", "caps": []any{"read", "write", "own"}, "uses": 1.0, "ttl_seconds": 300.0}
	got, _ := json.Marshal(d.minted[0])
	if b, _ := json.Marshal(want); !bytes.Equal(got, b) {
		t.Errorf("asked for %s, want %s", got, b)
	}

	if strings.Contains(d.bearers[0], d.idToken) || !strings.HasPrefix(d.bearers[0], "Bearer ") {
		t.Error("the mint did not use an acting token")
	}

	f, paths, err := profile.Load("build-bot")
	if err != nil {
		t.Fatal(err)
	}

	if f.UsesOIDC() || f.Directory != env.Directory || f.Tenant != "acme" || f.Network.Scope != "loopback" || f.StatefsAI != nil || f.AllowEnvOverride {
		t.Errorf("the agent's profile: %+v", f)
	}

	key, err := os.ReadFile(paths.IdentityPath(f))
	if err != nil || !strings.Contains(string(key), `"build-bot-`) {
		t.Errorf("the agent's key: %v", err)
	}

	for _, secret := range []string{d.tokens[0], d.idToken} {
		if strings.Contains(said, secret) {
			t.Errorf("it printed a secret:\n%s", said)
		}
	}

	if !strings.Contains(said, "parley profile use build-bot") || !strings.Contains(said, "parley login --profile sso") {
		t.Errorf("it said:\n%s", said)
	}

	if _, err := os.Stat(profile.DefaultPinPath()); err == nil {
		t.Error("it changed the machine's default without --use")
	}

	// The agent acts for itself now, and cannot make another one.
	agent := plugin.EnvFromProcess()
	if agent.Profile.Name != "build-bot" || plugin.UsesOIDC(agent) {
		t.Fatalf("this process acts as %s", agent.Profile.Name)
	}

	if err := agentCreate(context.Background(), agent, []string{"second"}, &out); err == nil || !strings.Contains(err.Error(), "Only a person") {
		t.Errorf("an agent made an agent: %v", err)
	}
}

func TestAgentCreateNarrowsAndUses(t *testing.T) {
	env, d := agentWorld(t)
	captureStdout(t, func() {
		if err := agentCreate(context.Background(), env, []string{"reader", "--caps", "read", "--use"}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	})

	if got := d.minted[0]["caps"].([]any); len(got) != 1 || got[0] != "read" {
		t.Errorf("caps %v", got)
	}

	if b, _ := os.ReadFile(profile.DefaultPinPath()); strings.TrimSpace(string(b)) != "reader" {
		t.Errorf("the default is %q", b)
	}
}

// What parley can refuse itself is refused before the directory is asked.
func TestAgentCreateRefusesFirst(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		host bool
		org  string
		want string
	}{
		"no name":               {args: nil, org: "acme", want: "usage"},
		"two names":             {args: []string{"a", "b"}, org: "acme", want: "unexpected"},
		"a name in capitals":    {args: []string{"Bot"}, org: "acme", want: "32 characters"},
		"a long name":           {args: []string{strings.Repeat("a", 33)}, org: "acme", want: "32 characters"},
		"a path":                {args: []string{"a..b"}, org: "acme", want: "profile name"},
		"a profile that exists": {args: []string{"sso"}, org: "acme", want: "already has a profile sso"},
		"the old layout's name": {args: []string{"legacy"}, org: "acme", want: "already has a profile legacy"},
		"manage":                {args: []string{"bot", "--caps", "read,manage"}, org: "acme", want: `cannot hold "manage"`},
		"no caps":               {args: []string{"bot", "--caps", ","}, org: "acme", want: "empty"},
		"no organization":       {args: []string{"bot"}, want: "no organization yet"},
		"an agent session":      {args: []string{"bot"}, host: true, org: "acme", want: "--as-person"},
	} {
		t.Run(name, func(t *testing.T) {
			env, d := agentWorld(t)
			env.Tenant = c.org
			if c.host {
				t.Setenv("CLAUDECODE", "1")
			}

			err := agentCreate(context.Background(), env, c.args, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}

			if len(d.minted) != 0 || len(d.exchanged) != 0 || !slices.Equal(profile.List(), []string{"sso"}) {
				t.Errorf("it asked the directory (%v) or made a profile (%v)", d.minted, profile.List())
			}
		})
	}
}

func TestAnAgentSessionMakesAnAgentOnlyWhenThePersonAsked(t *testing.T) {
	env, d := agentWorld(t)
	t.Setenv("CLAUDECODE", "1")
	if err := agentCreate(context.Background(), env, []string{"bot"}, &bytes.Buffer{}); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Fatalf("without the flag: %v", err)
	}

	plugin.SetActAs(plugin.ActAs{AsPerson: true})
	captureStdout(t, func() {
		if err := agentCreate(context.Background(), env, []string{"bot"}, &bytes.Buffer{}); err != nil || len(d.minted) != 1 {
			t.Errorf("with it: %v", err)
		}
	})
}

// A refusal by the directory leaves no profile behind.
func TestAgentCreateRefusedByTheDirectory(t *testing.T) {
	for name, c := range map[string]struct {
		refuse func(http.ResponseWriter)
		want   string
	}{
		"not an admin, or not their organization": {func(w http.ResponseWriter) {
			writeCode(w, http.StatusForbidden, "identity_provider_session", "an identity provider session cannot do this")
		}, "ask an admin for an enrollment URL"},
		"a directory without this": {func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) }, "cannot make agents from a person's sign-in"},
		"no token in the answer":   {func(w http.ResponseWriter) { writeJSONAnswer(w, http.StatusOK, map[string]any{}) }, "without an invitation"},
		"an error":                 {func(w http.ResponseWriter) { writeCode(w, http.StatusInternalServerError, "", "broken") }, "broken"},
	} {
		t.Run(name, func(t *testing.T) {
			env, d := agentWorld(t)
			d.refuse = c.refuse
			err := agentCreate(context.Background(), env, []string{"bot"}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}

			if !slices.Equal(profile.List(), []string{"sso"}) {
				t.Errorf("profiles: %v", profile.List())
			}
		})
	}
}

func TestAgentCreateThatCannotEnrollCanBeRunAgain(t *testing.T) {
	env, d := agentWorld(t)
	d.dead = true
	err := agentCreate(context.Background(), env, []string{"bot"}, &bytes.Buffer{})
	if !errors.Is(err, enroll.ErrTokenRejected) || !strings.Contains(err.Error(), "run the command again") || strings.Contains(err.Error(), d.tokens[0]) {
		t.Fatalf("got %v", err)
	}

	if !slices.Equal(profile.List(), []string{"sso"}) {
		t.Fatalf("profiles: %v", profile.List())
	}

	d.dead = false
	captureStdout(t, func() {
		if err := agentCreate(context.Background(), env, []string{"bot"}, &bytes.Buffer{}); err != nil {
			t.Error(err)
		}
	})
}

// The key is there and only the check failed: the agent exists at the
// directory, so its key stays.
func TestAgentCreateKeepsAnEnrolledKey(t *testing.T) {
	env, _ := agentWorld(t)
	old := enrollAgent
	t.Cleanup(func() { enrollAgent = old })
	enrollAgent = func(context.Context, []string) error {
		path := profile.PathsFor("bot").IdentityPath(profile.File{})
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}

		return errors.New("enrolled but the token exchange failed")
	}

	err := agentCreate(context.Background(), env, []string{"bot"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "parley --profile bot whoami") || !slices.Contains(profile.List(), "bot") {
		t.Errorf("got %v; profiles %v", err, profile.List())
	}
}

func TestGuidedSetupMakesAnAgent(t *testing.T) {
	do, did := guideWorld(t)
	_, asked, err := runGuide(t, do, "1\n3\nMy Bot\nmy-bot\n1\n1\n")
	want := []string{"hosts, parley on", "create statefs-io --directory " + defaultDirectory + " --auth oidc --use", "login", "agent my-bot"}
	if err != nil || !slices.Equal(*did, want) {
		t.Fatalf("did %v, %v", *did, err)
	}

	if !strings.Contains(asked, "make the agent my-bot") || !strings.Contains(asked, "32 characters") {
		t.Errorf("asked:\n%s", asked)
	}

	// The person is signed in when the agent is refused, and is told so.
	do, _ = guideWorld(t)
	do.Agent = func(context.Context, string) error { return errors.New("not an admin") }
	if _, _, err = runGuide(t, do, "1\n3\nmy-bot\n1\n1\n"); err == nil || !strings.Contains(err.Error(), "you are signed in") {
		t.Errorf("got %v", err)
	}
}

func TestSponsorAway(t *testing.T) {
	for _, err := range []error{
		errors.New(`token exchange: HTTP 403: {"code":"sponsor_inactive","error":"the sponsor has not signed in"}`),
		&plugin.DirectoryError{Status: 403, Code: "sponsor_inactive"},
	} {
		if !plugin.SponsorAway(err) {
			t.Errorf("not seen: %v", err)
		}
	}

	if plugin.SponsorAway(nil) || plugin.SponsorAway(errors.New("no seat")) {
		t.Error("seen where it is not")
	}
}

// captureStdout is what f prints, its errors included.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	out, errs := captureOutput(t, func() error { f(); return nil })
	return out + errs
}
