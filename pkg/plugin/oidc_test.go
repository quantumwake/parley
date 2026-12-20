package plugin

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/profile"
)

const testIssuer = "http://idp.statefs.localhost:1"

// oidcProfile makes an oidc profile for directory and selects it.
func oidcProfile(t *testing.T, name, directory string) profile.Paths {
	t.Helper()
	paths := makeProfile(t, name, directory, func(f *profile.File) {
		f.Tenant = "demo"
		f.Auth = profile.Auth{Kind: profile.AuthOIDC, Issuer: testIssuer, ClientID: "parley", Scopes: []string{"offline_access"}, Flow: "device"}
	})
	t.Setenv("PARLEY_PROFILE", name)
	return paths
}

// fakeJWT is an unsigned token with claims: the shape, not a credential.
func fakeJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	b, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}

	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc(b) + ".sig"
}

// signIn writes the token store oidcauth keeps after a login.
func signIn(t *testing.T, paths profile.Paths, subject, idToken string, exp time.Time, refresh string) {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"version": 1, "issuer": testIssuer, "client_id": "parley", "sub": subject,
		"id_token": idToken, "refresh_token": refresh, "exp": exp.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(paths.Root, "tokens")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "oidc.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// exchangeDirectory answers /auth/token with an acting token for username
// when the exchange presents wantIDToken, and 401 otherwise.
func exchangeDirectory(t *testing.T, wantIDToken, username string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	acting := fakeJWT(t, map[string]any{"sub": username, "tenant": "demo", "caps": []string{"read", "write", "own"}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/auth/token" || body["id_token"] != wantIDToken || body["assertion"] != "" {
			http.Error(w, `{"error":"no"}`, http.StatusUnauthorized)
			return
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"token": acting, "expires_in": 120})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCredentialsFollowTheAuthKind(t *testing.T) {
	profileWorld(t)
	makeProfile(t, "keys", "http://127.0.0.1:1", nil)
	t.Setenv("PARLEY_PROFILE", "keys")
	env := EnvFromProcess()
	if c := Credentials(env); c.KeyFile != env.IdentityPath || c.IDTokenSource != nil || c.IDTokenCommand != "" || AuthKind(env) != "keypair" {
		t.Fatalf("keypair credentials %+v", c)
	}

	oidcProfile(t, "sso", "http://127.0.0.1:1")
	env = EnvFromProcess()
	c := Credentials(env)
	if c.KeyFile != "" || c.Identity != nil || c.Tenant != "demo" || AuthKind(env) != "oidc" {
		t.Fatalf("oidc credentials %+v", c)
	}

	if c.IDTokenSource == nil || c.IDTokenCommand != "" {
		t.Fatalf("the token is not asked for in process: %+v", c)
	}

	if env.IdentityPath != "" {
		t.Fatalf("an oidc profile acts with identity file %q", env.IdentityPath)
	}
}

// Not signed in: every command that talks to the directory refuses before
// anything is sent, with the error main exits 3 on.
func TestNotSignedInSendsNothing(t *testing.T) {
	profileWorld(t)
	var hits atomic.Int32
	dir := exchangeDirectory(t, "x", "demo.alice", &hits)
	oidcProfile(t, "sso", dir.URL)
	env := EnvFromProcess()
	ctx := context.Background()

	if _, err := StoreFromEnv(env); !SignInLost(err) || !strings.Contains(err.Error(), "parley login --profile sso") {
		t.Fatalf("store: %v", err)
	}

	if _, err := claimsOf(ctx, env); !errors.Is(err, oidcauth.ErrSignInRequired) {
		t.Fatalf("claims: %v", err)
	}

	if err := WhoAmI(ctx, env, io.Discard); !errors.Is(err, oidcauth.ErrSignInRequired) {
		t.Fatalf("whoami: %v", err)
	}

	if err := CleanupConformance(ctx, env, dir.URL, true, io.Discard); !errors.Is(err, oidcauth.ErrSignInRequired) {
		t.Fatalf("cleanup: %v", err)
	}

	if hits.Load() != 0 {
		t.Fatalf("the directory was contacted %d times", hits.Load())
	}

	if line := sessionStart(ctx, env, true); !strings.Contains(line, "parley login --profile sso") || strings.Contains(line, "enroll") {
		t.Fatalf("session start says %q", line)
	}
}

// Signed in: the exchange presents the id-token command's output, and the
// directory's username for the sign-in is learned, kept, and bound to it.
func TestSignedInExchangesTheIDTokenAndLearnsTheSeat(t *testing.T) {
	profileWorld(t)
	idToken := fakeJWT(t, map[string]any{"iss": testIssuer, "sub": "subject-1"})
	var hits atomic.Int32
	dir := exchangeDirectory(t, idToken, "demo.alice", &hits)
	paths := oidcProfile(t, "sso", dir.URL)
	signIn(t, paths, "subject-1", idToken, time.Now().Add(time.Hour), "refresh")
	env := EnvFromProcess()

	if got := authorOf(env); got != "" {
		t.Fatalf("author before any exchange = %q", got)
	}

	cl, err := LearnSeat(context.Background(), env)
	if err != nil || cl.Sub != "demo.alice" {
		t.Fatalf("claims %+v, %v", cl, err)
	}

	if got := authorOf(env); got != "demo.alice" {
		t.Fatalf("author = %q", got)
	}

	if who, ok := enrolledAs(env); !ok || who != "demo.alice" {
		t.Fatalf("enrolledAs = %q, %v", who, ok)
	}

	scope := cacheScope(env)
	if scope == "" || scope == env.IdentityPath {
		t.Fatalf("cache scope %q", scope)
	}

	// Another person signs in to the same profile: nothing of the first
	// sign-in is theirs.
	signIn(t, paths, "subject-2", idToken, time.Now().Add(time.Hour), "refresh")
	if got := authorOf(env); got != "" {
		t.Fatalf("the second sign-in inherited author %q", got)
	}

	if cacheScope(env) == scope {
		t.Fatal("two sign-ins share a ticket cache")
	}

	if err := os.MkdirAll(filepath.Join(env.DataDir, "cache", "x"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := ForgetSignIn(env); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{seatPath(env), filepath.Join(env.DataDir, "cache")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s survived ForgetSignIn", p)
		}
	}
}

// The token comes from this process: no program is started, so it works where
// the parley file is gone or there is no shell. With no sign-in the client's
// error says how to sign in, and a wait knows that it is lost.
func TestTheTokenSourceAsksInProcess(t *testing.T) {
	profileWorld(t)
	paths := oidcProfile(t, "sso", "http://127.0.0.1:1")
	t.Setenv("PATH", "")
	env := EnvFromProcess()
	env.Self = "/gone/parley"
	src := Credentials(env).IDTokenSource
	_, err := src.IDToken(context.Background())
	if !errors.Is(err, oidcauth.ErrSignInRequired) || !strings.Contains(err.Error(), "run: parley login --profile sso") {
		t.Fatalf("not signed in: %v", err)
	}

	token := fakeJWT(t, map[string]any{"sub": "subject-1"})
	signIn(t, paths, "subject-1", token, time.Now().Add(time.Hour), "r")
	if got, err := src.IDToken(context.Background()); err != nil || got != token {
		t.Fatalf("%q, %v", got, err)
	}

	// The ticket cache is shared between processes: the same sign-in has the
	// same key in each, and another sign-in or profile has another one.
	key := func(env Env) string { return Credentials(env).IDTokenSource.(tokenSource).CacheKey() }
	first := key(env)
	if first != key(EnvFromProcess()) {
		t.Error("two processes of one sign-in do not share a key")
	}

	if strings.Contains(first, token) {
		t.Error("the key holds the token")
	}

	signIn(t, paths, "subject-2", token, time.Now().Add(time.Hour), "r")
	if key(env) == first {
		t.Error("two people share a key")
	}

	other := oidcProfile(t, "other", "http://127.0.0.1:1")
	signIn(t, other, "subject-1", token, time.Now().Add(time.Hour), "r")
	if key(EnvFromProcess()) == first {
		t.Error("two profiles share a key")
	}
}

// An oidc profile has no identity files, so no pin and no identity check
// applies to it.
func TestOIDCProfileHasNoIdentityPins(t *testing.T) {
	profileWorld(t)
	oidcProfile(t, "sso", "http://127.0.0.1:1")
	t.Setenv("PARLEY_IDENTITY", "/elsewhere/identity")
	env := EnvFromProcess()
	if got := env.ResolveActing("s1", t.TempDir()); got.IdentityPath != "" {
		t.Fatalf("a pin moved an oidc profile to %q", got.IdentityPath)
	}

	if err := IdentityFits(env); err != nil {
		t.Fatal(err)
	}

	if _, err := agentClient(env, time.Second); !errors.Is(err, ErrStatefsAIOff) {
		t.Fatalf("statefs.ai agent client: %v", err)
	}
}

func TestSignInLost(t *testing.T) {
	for err, want := range map[error]bool{
		nil: false,
		errors.New("client: id token source: oidcauth: sign in again; run: parley login --profile x"): true,
		errors.New("client: id token source: oidcauth: provider down"):                                false,
		errors.New("client: id token source: some tool"):                                              false,
		oidcauth.ErrSignInRequired: true,
		errors.New("HTTP 401"):     false,
	} {
		if got := SignInLost(err); got != want {
			t.Errorf("SignInLost(%v) = %v", err, got)
		}
	}

	if !refusedForGood(Env{}, errors.New("route: client: id token source: oidcauth: sign in again")) {
		t.Fatal("a lost sign-in does not end a wait")
	}
}

func TestIDTokenTransientAndSignInLines(t *testing.T) {
	for msg, want := range map[string]bool{
		"client: id token source: context deadline exceeded":        true,
		"client: id token source: " + oidcauth.ErrBusy.Error():      true,
		"client: id token source: oidcauth: sign in again: refused": false,
	} {
		if got := isTransientUnreachable(errors.New(msg)); got != want {
			t.Errorf("transient(%q) = %v", msg, got)
		}
	}

	env := Env{Profile: Profile{Name: "sso"}}
	refused := errors.New("client: id token source: oidcauth: sign in again: the provider refused this sign-in (invalid_grant: ...)")
	if line := SignInLine(env, refused); !strings.Contains(line, "the identity provider refused the sign-in") || !strings.Contains(line, "parley login --profile sso") {
		t.Fatalf("invalid_grant line %q", line)
	}

	if line := SignInLine(env, errors.New("HTTP 500")); line != "" {
		t.Fatalf("an unrelated error got line %q", line)
	}

	err := signInFailure(env, map[string]error{"c": refused}, []string{"c"})
	if !SignInLost(err) || strings.Contains(err.Error(), "identity file") || !strings.Contains(err.Error(), "parley login --profile sso") {
		t.Fatalf("wait failure %v", err)
	}

	err = signInFailure(env, map[string]error{"c": fmt.Errorf("%w: x", ErrSignInChanged)}, []string{"c"})
	if !SignInChanged(err) || SignInLost(err) || !refusedForGood(env, err) {
		t.Fatalf("changed sign-in failure %v", err)
	}
}

// The seat holds for one sign-in at one directory and tenant, and an
// exchange during which the sign-in changed binds nothing.
func TestSeatIsBoundToTheSignInDirectoryAndTenant(t *testing.T) {
	profileWorld(t)
	paths := oidcProfile(t, "sso", "http://127.0.0.1:1")
	signIn(t, paths, "subject-a", fakeJWT(t, map[string]any{"sub": "subject-a"}), time.Now().Add(time.Hour), "r")
	env := EnvFromProcess()
	before := signInBefore(env)
	recordSeat(env, before, Claims{Sub: "demo.a", Tenant: "demo"})
	if got := authorOf(env); got != "demo.a" {
		t.Fatalf("author = %q", got)
	}

	other := env
	other.Tenant = "other"
	if got := authorOf(other); got != "" {
		t.Fatalf("another tenant inherited %q", got)
	}

	other = env
	other.Directory = "http://127.0.0.1:2"
	if got := authorOf(other); got != "" {
		t.Fatalf("another directory inherited %q", got)
	}

	// B signs in while A's exchange is in flight: A's answer binds nothing.
	if err := os.Remove(seatPath(env)); err != nil {
		t.Fatal(err)
	}

	signIn(t, paths, "subject-b", fakeJWT(t, map[string]any{"sub": "subject-b"}), time.Now().Add(time.Hour), "r")
	recordSeat(env, before, Claims{Sub: "demo.a", Tenant: "demo"})
	if got := authorOf(env); got != "" {
		t.Fatalf("subject-b was bound to A's name %q", got)
	}
}

// A store is never built for a sign-in whose name is unknown: it learns
// it once, or refuses.
func TestStoreLearnsAMissingSeat(t *testing.T) {
	profileWorld(t)
	idToken := fakeJWT(t, map[string]any{"iss": testIssuer, "sub": "subject-1"})
	var hits atomic.Int32
	dir := exchangeDirectory(t, idToken, "demo.alice", &hits)
	paths := oidcProfile(t, "sso", dir.URL)
	signIn(t, paths, "subject-1", "not-the-token", time.Now().Add(time.Hour), "refresh")
	env := EnvFromProcess()
	if _, err := StoreFromEnv(env); err == nil || !strings.Contains(err.Error(), "has not named this sign-in") {
		t.Fatalf("a refused exchange built a store: %v", err)
	}

	signIn(t, paths, "subject-1", idToken, time.Now().Add(time.Hour), "refresh")
	if _, err := StoreFromEnv(env); err != nil {
		t.Fatal(err)
	}

	if got := authorOf(env); got != "demo.alice" {
		t.Fatalf("author = %q", got)
	}
}

// A store's requests stop at a sign-out or a sign-in as someone else, and
// each fresh acting token refreshes the recorded name.
func TestTheGuardFollowsTheSignIn(t *testing.T) {
	profileWorld(t)
	acting := fakeJWT(t, map[string]any{"sub": "demo.renamed", "tenant": "demo"})
	var hits atomic.Int32
	dir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": acting, "expires_in": 60})
	}))
	t.Cleanup(dir.Close)
	paths := oidcProfile(t, "sso", dir.URL)
	signIn(t, paths, "subject-1", "x.y.z", time.Now().Add(time.Hour), "r")
	env := EnvFromProcess()
	base := signInBefore(env)
	recordSeat(env, base, Claims{Sub: "demo.alice"})
	g := &signInGuard{next: http.DefaultTransport, env: env, base: base}
	post := func() error {
		req, _ := http.NewRequest(http.MethodPost, dir.URL+"/auth/token", bytes.NewReader([]byte("{}")))
		resp, err := g.RoundTrip(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}

	if err := post(); err != nil {
		t.Fatal(err)
	}

	if got := authorOf(env); got != "demo.renamed" {
		t.Fatalf("a renamed seat is still %q", got)
	}

	signIn(t, paths, "subject-2", "x.y.z", time.Now().Add(time.Hour), "r")
	if err := post(); !SignInChanged(err) {
		t.Fatalf("after a re-login as someone else: %v", err)
	}

	if err := os.Remove(filepath.Join(paths.Root, "tokens", "oidc.json")); err != nil {
		t.Fatal(err)
	}

	n := hits.Load()
	if err := post(); !SignInLost(err) {
		t.Fatalf("after a sign-out: %v", err)
	}

	if hits.Load() != n {
		t.Fatal("a signed-out store still sent a request")
	}
}

// A session that lost its sign-in says so on its next prompt instead of
// going quiet.
func TestInjectSaysTheSignInIsLost(t *testing.T) {
	profileWorld(t)
	oidcProfile(t, "sso", "http://127.0.0.1:1")
	env := EnvFromProcess()
	if err := saveSub(env, Subscription{Name: "c", ID: "id", Mode: "full"}); err != nil {
		t.Fatal(err)
	}

	text, _, _, _ := injectLines(context.Background(), env)
	if !strings.Contains(text, "profile sso is not signed in") || !strings.Contains(text, "parley login --profile sso") {
		t.Fatalf("inject said %q", text)
	}
}

// A signed-in oidc session is not told to switch identities: it has one.
func TestSessionStartInAnOIDCProfileOffersNoIdentitySwitch(t *testing.T) {
	profileWorld(t)
	var hits atomic.Int32
	dir := exchangeDirectory(t, "x", "demo.alice", &hits)
	paths := oidcProfile(t, "sso", dir.URL)
	signIn(t, paths, "subject-1", "x.y.z", time.Now().Add(time.Hour), "r")
	env := EnvFromProcess()
	recordSeat(env, signInBefore(env), Claims{Sub: "demo.alice"})
	line := sessionStart(context.Background(), env, true)
	if !strings.Contains(line, `enrolled as "demo.alice"`) || strings.Contains(line, "identity use") || !strings.Contains(line, "one sign-in") {
		t.Fatalf("session start: %q", line)
	}
}
