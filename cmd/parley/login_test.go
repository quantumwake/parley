package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// oidcWorld is a throwaway HOME with one oidc profile, selected, whose
// issuer is a provider that counts every request it gets.
func oidcWorld(t *testing.T) (paths profile.Paths, issuer string, hits *atomic.Int32) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PARLEY_HOME", filepath.Join(home, "parley-home"))
	for _, k := range []string{"STATEFS_DIRECTORY", "STATEFS_KEY_FILE", "STATEFS_TENANT", "STATEFS_AI_CONFIG", "STATEFS_AI_DATA", "STATEFS_AI_APP", "PARLEY_PROFILE", "PARLEY_SESSION"} {
		t.Setenv(k, "")
	}
	prev := netfence.Current()
	t.Cleanup(func() { netfence.Set(prev) })

	hits = &atomic.Int32{}
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "the test provider answers nothing", http.StatusTeapot)
	}))
	t.Cleanup(idp.Close)

	err := cmdProfile([]string{"create", "sso", "--directory", "http://127.0.0.1:1", "--tenant", "demo", "--network", "loopback",
		"--auth", "oidc", "--issuer", idp.URL, "--client-id", "parley", "--flow", "device"})
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("PARLEY_PROFILE", "sso")
	return profile.PathsFor("sso"), idp.URL, hits
}

func writeTokens(t *testing.T, paths profile.Paths, issuer, idToken string, exp time.Time, refresh string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{
		"version": 1, "issuer": issuer, "client_id": "parley", "sub": "subject-1",
		"id_token": idToken, "refresh_token": refresh, "exp": exp.Unix(),
	})
	if err := os.MkdirAll(filepath.Join(paths.Root, "tokens"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(paths.Root, "tokens", "oidc.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func testJWT(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(claims)) + ".sig"
}

func TestProfileCreateOIDC(t *testing.T) {
	_, issuer, _ := oidcWorld(t)
	f, _, err := profile.Load("sso")
	if err != nil {
		t.Fatal(err)
	}

	if !f.UsesOIDC() || f.Auth.Issuer != issuer || f.Auth.ClientID != "parley" || f.Auth.Flow != "device" || len(f.Auth.Scopes) != 1 || f.Auth.Scopes[0] != "offline_access" || f.Auth.Identity != "" {
		t.Fatalf("created %+v", f.Auth)
	}

	// oidc is the default: --issuer and --client-id alone make an oidc profile.
	if err := cmdProfile([]string{"create", "g", "--issuer", issuer, "--client-id", "parley", "--directory", "http://127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}

	if g, _, err := profile.Load("g"); err != nil || !g.UsesOIDC() || g.Auth.Issuer != issuer {
		t.Fatalf("profile g %+v, %v; want oidc", g, err)
	}

	// No issuer: the directory's list is asked, and an empty one refuses.
	empty, _ := providersDirectory(t, http.StatusOK, `{"providers":[]}`)
	for _, args := range [][]string{
		{"create", "a", "--auth", "oidc", "--client-id", "parley", "--directory", empty.URL},    // no issuer, none listed
		{"create", "f", "--auth", "oidc", "--client-id", "parley"},                              // no issuer, default directory unreachable
		{"create", "b", "--auth", "oidc", "--issuer", issuer},                                   // no client id
		{"create", "c", "--auth", "keypair", "--issuer", issuer, "--client-id", "parley"},       // oidc flags on a keypair profile
		{"create", "d", "--auth", "saml", "--issuer", issuer},                                   // unknown kind
		{"create", "e", "--auth", "oidc", "--issuer", "http://idp.example", "--client-id", "p"}, // http off loopback
	} {
		if err := cmdProfile(args); err == nil {
			t.Errorf("profile %v: created", args)
		}
	}
}

// `parley auth id-token` runs under hooks and waits, where nobody is at the
// keyboard: without a usable sign-in it exits 3 and never starts one.
func TestIDTokenNeverSignsIn(t *testing.T) {
	paths, issuer, hits := oidcWorld(t)
	ctx := context.Background()

	var out, errb bytes.Buffer
	if code := cmdIDToken(ctx, nil, &out, &errb); code != oidcauth.ExitSignInRequired || out.Len() != 0 || !strings.Contains(errb.String(), "parley login --profile sso") {
		t.Fatalf("not signed in: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}

	// Expired, and nothing to refresh with: still no sign-in started.
	writeTokens(t, paths, issuer, testJWT(`{"sub":"subject-1"}`), time.Now().Add(-time.Hour), "")
	out.Reset()
	errb.Reset()
	if code := cmdIDToken(ctx, nil, &out, &errb); code != oidcauth.ExitSignInRequired || out.Len() != 0 {
		t.Fatalf("expired: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}

	if hits.Load() != 0 {
		t.Fatalf("the provider was contacted %d times (a sign-in was started)", hits.Load())
	}

	// A current token is printed alone, from the cache.
	token := testJWT(`{"sub":"subject-1"}`)
	writeTokens(t, paths, issuer, token, time.Now().Add(time.Hour), "r")
	out.Reset()
	if code := cmdIDToken(ctx, nil, &out, &errb); code != oidcauth.ExitOK || out.String() != token+"\n" {
		t.Fatalf("signed in: exit %d, stdout %q", code, out.String())
	}

	if hits.Load() != 0 {
		t.Fatal("a fresh token went to the provider")
	}

	if code := cmdIDToken(ctx, []string{"extra"}, &out, &errb); code != oidcauth.ExitFailure {
		t.Fatalf("an argument: exit %d", code)
	}
}

// What an agent session prints goes into its transcript, so it cannot print
// the person's token; parley's own sign-in still works there. The exit is not
// 3, which would say that the person must sign in again.
func TestIDTokenIsNotPrintedInAnAgentSession(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}}}
	env := accountsWorld(t, f, "acme")
	t.Setenv("CLAUDECODE", "1")
	plugin.SetActAs(plugin.ActAs{AsPerson: true, CrossTenant: true})
	t.Cleanup(func() { plugin.SetActAs(plugin.ActAs{}) })
	if plugin.AgentHost() == "" {
		t.Fatal("not an agent session")
	}

	var out, errb bytes.Buffer
	code := cmdIDToken(context.Background(), nil, &out, &errb)
	if code != oidcauth.ExitFailure || out.Len() != 0 || strings.Contains(errb.String(), f.idToken) || strings.Contains(errb.String(), "--") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}

	if !strings.Contains(errb.String(), "refused in an agent session") || !strings.Contains(errb.String(), "unset STATEFS_ID_TOKEN_COMMAND") || strings.Count(errb.String(), "\n") != 1 {
		t.Errorf("stderr %q", errb.String())
	}

	if _, err := plugin.StoreFromEnv(env); err != nil {
		t.Errorf("parley itself cannot sign in: %v", err)
	}

	if len(f.exchanged) == 0 {
		t.Error("nothing was exchanged")
	}
}

func TestIDTokenInAKeypairProfileFails(t *testing.T) {
	oidcWorld(t)
	if err := cmdProfile([]string{"create", "keys", "--directory", "http://127.0.0.1:1", "--network", "loopback"}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PARLEY_PROFILE", "keys")
	var out, errb bytes.Buffer
	if code := cmdIDToken(context.Background(), nil, &out, &errb); code != oidcauth.ExitFailure || out.Len() != 0 {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}

	if err := cmdLogin(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "enrolled key") {
		t.Fatalf("login in a keypair profile: %v", err)
	}
}

func TestEnrollRefusedInAnOIDCProfile(t *testing.T) {
	paths, _, _ := oidcWorld(t)
	err := cmdEnroll(context.Background(), []string{"http://127.0.0.1:1/enroll#en_token"})
	if !errors.Is(err, plugin.ErrOIDCEnroll) || !strings.Contains(err.Error(), "parley login") {
		t.Fatalf("enroll: %v", err)
	}

	if entries, _ := os.ReadDir(paths.Identities); len(entries) != 0 {
		t.Fatal("enroll wrote an identity")
	}
}

func TestAuthStatusNeverPrintsATokenOrSecret(t *testing.T) {
	paths, issuer, _ := oidcWorld(t)
	token := testJWT(`{"sub":"subject-1"}`)
	writeTokens(t, paths, issuer, token, time.Now().Add(time.Hour), "refresh-secret")
	var out bytes.Buffer
	if err := authStatus(&out, plugin.EnvFromProcess()); err != nil {
		t.Fatal(err)
	}

	s := out.String()
	if !strings.Contains(s, "auth:       oidc") || !strings.Contains(s, "signed in:  yes, as subject-1") || !strings.Contains(s, "refreshes unattended") {
		t.Fatalf("status:\n%s", s)
	}

	if strings.Contains(s, token) || strings.Contains(s, "refresh-secret") {
		t.Fatalf("status printed a token:\n%s", s)
	}
}

func TestLogoutThenCommandsNeedLogin(t *testing.T) {
	paths, issuer, _ := oidcWorld(t)
	writeTokens(t, paths, issuer, testJWT(`{"sub":"subject-1"}`), time.Now().Add(time.Hour), "")
	if err := cmdLogout(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(paths.Root, "tokens", "oidc.json")); !os.IsNotExist(err) {
		t.Fatal("logout kept the sign-in")
	}

	_, err := plugin.StoreFromEnv(plugin.EnvFromProcess())
	if !plugin.SignInLost(err) {
		t.Fatalf("a command after logout: %v (main exits 3 only on SignInLost)", err)
	}
}

// Inputs that name an identity file are refused in an oidc profile, not
// silently ignored.
func TestKeyOnlyInputsRefusedInAnOIDCProfile(t *testing.T) {
	oidcWorld(t)
	ctx := context.Background()
	for name, run := range map[string]func() error{
		"post --identity":   func() error { return cmdConversation(ctx, []string{"post", "c", "--text", "x", "--identity", "other"}) },
		"delete --identity": func() error { return cmdDelete(ctx, []string{"c", "--identity", "other"}) },
		"identity use":      func() error { return cmdIdentity(ctx, []string{"use", "other"}) },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "does not apply") {
			t.Errorf("%s: %v", name, err)
		}
	}

	if err := cmdProfile([]string{"create", "k", "--auth", "keypair", "--scopes", "openid"}); err == nil || !strings.Contains(err.Error(), "--scopes") {
		t.Fatalf("--auth keypair --scopes: %v", err)
	}

	if err := cmdProfile([]string{"create", "k2", "--directory", "http://127.0.0.1:1"}); err != nil {
		t.Fatalf("a plain keypair profile (no --scopes): %v", err)
	}
}
