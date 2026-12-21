package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// fakeAccounts is a directory with accounts (statefs RFC-0031) for one
// signed-in person, or, with accounts off, one that only exchanges.
type fakeAccounts struct {
	idToken  string
	accounts bool     // serves /api/v1/account…
	closed   bool     // sign-up closed and no account: 403 signup_closed
	signup   string   // the policy that refusal names: "invite", "closed", "" (older)
	mapped   []string // seats the provider's claims give
	refused  string   // a tenant whose exchange answers 401
	answers  string   // a tenant that each exchange answers for, as an older directory
	invites  map[string]plugin.Org

	mu        sync.Mutex
	orgs      []plugin.Org // the account's own seats
	exchanged []string     // the tenant each exchange asked for
}

func (f *fakeAccounts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if r.URL.Path == "/auth/token" {
		f.exchange(w, r)
		return
	}

	if !f.accounts || !strings.HasPrefix(r.URL.Path, "/api/v1/account") {
		http.NotFound(w, r)
		return
	}

	if r.Header.Get("Authorization") != "Bearer "+f.idToken {
		writeCode(w, http.StatusUnauthorized, "invalid_credentials", "invalid credentials")
		return
	}

	redeem := r.URL.Path == "/api/v1/account/invitations/redeem"
	if f.closed && r.Method == http.MethodPost && !(f.signup == "invite" && redeem) {
		f.signupClosed(w)
		return
	}

	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch r.URL.Path {
	case "/api/v1/account":
		writeJSONAnswer(w, http.StatusOK, map[string]any{"exists": true, "signup": "open", "username": "acct-ana-1",
			"tenants": f.orgs, "mapped_tenants": f.mapped, "can_create": true})
	case "/api/v1/account/tenants":
		org := plugin.Org{Slug: body["slug"], DisplayName: body["display_name"], IsAdmin: true, CreatedByMe: true}
		if org.Slug == "" {
			org.Slug = strings.ToLower(org.DisplayName) + "-a1b2c3"
		}
		f.orgs = append(f.orgs, org)
		writeJSONAnswer(w, http.StatusCreated, map[string]any{"tenant": org})
	case "/api/v1/account/invitations/redeem":
		org, ok := f.invites[body["token"]]
		if !ok {
			writeCode(w, http.StatusNotFound, "invitation_not_found", "no such invitation")
			return
		}
		delete(f.invites, body["token"])
		f.orgs = append(f.orgs, org)
		writeJSONAnswer(w, http.StatusOK, map[string]any{"tenant": org})
	default:
		http.NotFound(w, r)
	}
}

// exchange is POST /auth/token the way the directory chooses a seat.
func (f *fakeAccounts) exchange(w http.ResponseWriter, r *http.Request) {
	var body map[string]string
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body["id_token"] != f.idToken {
		writeCode(w, http.StatusUnauthorized, "", "invalid credentials")
		return
	}

	f.exchanged = append(f.exchanged, body["tenant"])
	candidates := append([]string{}, f.mapped...)
	for _, o := range f.orgs {
		candidates = append(candidates, o.Slug)
	}
	sort.Strings(candidates)

	tenant := body["tenant"]
	if f.answers != "" {
		tenant = f.answers
	}

	switch {
	case tenant != "" && tenant == f.refused:
		writeCode(w, http.StatusUnauthorized, "", "invalid credentials")
		return
	case len(candidates) == 0 && f.closed && f.signup == "invite":
		f.signupClosed(w)
		return
	case len(candidates) == 0 && f.closed:
		writeCode(w, http.StatusUnauthorized, "", "invalid credentials")
		return
	case len(candidates) == 0:
		writeCode(w, http.StatusForbidden, "no_seat", "signed in, but this account holds no seat yet")
		return
	case tenant == "" && len(candidates) > 1:
		writeJSONAnswer(w, http.StatusBadRequest, map[string]any{"error": "choose a tenant", "memberships": candidates})
		return
	case tenant == "":
		tenant = candidates[0]
	case !slices.Contains(candidates, tenant):
		writeCode(w, http.StatusUnauthorized, "", "invalid credentials")
		return
	}

	sub := "acct-ana-1"
	if slices.Contains(f.mapped, tenant) {
		sub = tenant + ".ana"
	}

	acting := testJWT(`{"sub":"` + sub + `","kind":"person","tenant":"` + tenant + `","caps":["read","write","own"]}`)
	writeJSONAnswer(w, http.StatusOK, map[string]any{"token": acting, "expires_in": 300})
}

// signupClosed is the 403 a person with no account gets where sign-up is
// not open, naming the policy the way statefs does (when the fake has one).
func (f *fakeAccounts) signupClosed(w http.ResponseWriter) {
	body := map[string]string{"error": "this identity provider's sign-up is closed", "code": "signup_closed"}
	if f.signup != "" {
		body["signup"] = f.signup
	}

	writeJSONAnswer(w, http.StatusForbidden, body)
}

func writeCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSONAnswer(w, status, map[string]string{"error": msg, "code": code})
}

func writeJSONAnswer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// accountsWorld is a throwaway HOME with an oidc profile "sso" at a fake
// accounts directory, signed in, its tenant as given ("" for none).
func accountsWorld(t *testing.T, f *fakeAccounts, tenant string) plugin.Env {
	t.Helper()
	return accountsWorldAt(t, f, f, tenant)
}

// accountsWorldAt is accountsWorld with h in front of f.
func accountsWorldAt(t *testing.T, f *fakeAccounts, h http.Handler, tenant string) plugin.Env {
	t.Helper()
	paths, issuer, _ := oidcWorld(t)
	f.idToken = testJWT(`{"iss":"` + issuer + `","sub":"subject-1","aud":"parley"}`)
	dir := httptest.NewServer(h)
	t.Cleanup(dir.Close)

	file, _, err := profile.Load("sso")
	if err != nil {
		t.Fatal(err)
	}

	file.Directory, file.Tenant = dir.URL, tenant
	if err := profile.Save(file); err != nil {
		t.Fatal(err)
	}

	writeTokens(t, paths, issuer, f.idToken, time.Now().Add(time.Hour), "refresh-1")
	script := filepath.Join(t.TempDir(), "parley")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho '"+f.idToken+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	env := plugin.EnvFromProcess()
	env.Self = script
	return env
}

func profileTenant(t *testing.T) string {
	t.Helper()
	f, _, err := profile.Load("sso")
	if err != nil {
		t.Fatal(err)
	}

	return f.Tenant
}

func answers(s string) *prompt {
	return &prompt{in: bufio.NewReader(strings.NewReader(s)), out: &bytes.Buffer{}}
}

// No organization: login says how to get one, and changes nothing.
func TestLoginWithNoOrganizationSaysHowToGetOne(t *testing.T) {
	f := &fakeAccounts{accounts: true}
	env := accountsWorld(t, f, "")
	var out bytes.Buffer
	if err := settleOrg(context.Background(), env, "", nil, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"in no organization yet", "org create", "org join <invitation link or code>"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("login said %q, want %q", out.String(), want)
		}
	}

	if profileTenant(t) != "" || len(f.exchanged) != 0 {
		t.Fatalf("tenant %q, exchanges %v", profileTenant(t), f.exchanged)
	}
}

// One organization: used, remembered, and the seat learned. An old
// profile's tenant (demo) the account holds no seat in is replaced.
func TestLoginWithOneOrganizationUsesIt(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme", DisplayName: "Acme", IsAdmin: true}}}
	env := accountsWorld(t, f, "demo")
	var out bytes.Buffer
	if err := settleOrg(context.Background(), env, "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if profileTenant(t) != "acme" || !strings.Contains(out.String(), "organization: acme, remembered in profile sso (was demo)") ||
		!strings.Contains(out.String(), "acting as acct-ana-1 in tenant acme") {
		t.Fatalf("tenant %q, said %q", profileTenant(t), out.String())
	}

	if got := plugin.EnvFromProcess(); got.Tenant != "acme" {
		t.Fatalf("the next command acts in %q", got.Tenant)
	}
}

// Several: with nobody to ask, login names --org and changes nothing;
// --org chooses; a prompt chooses by number; a remembered one is kept.
func TestLoginWithSeveralOrganizations(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}, {Slug: "globex"}}}
	env := accountsWorld(t, f, "")
	ctx := context.Background()

	var out bytes.Buffer
	err := settleOrg(ctx, env, "", nil, &out)
	if err == nil || !strings.Contains(err.Error(), "parley login --org <slug>") || !strings.Contains(err.Error(), "acme, globex") || profileTenant(t) != "" {
		t.Fatalf("no prompt: %v, tenant %q", err, profileTenant(t))
	}

	if err := settleOrg(ctx, env, "initech", nil, &out); err == nil || profileTenant(t) != "" {
		t.Fatalf("--org initech: %v, tenant %q", err, profileTenant(t))
	}

	if err := settleOrg(ctx, env, "globex", nil, &out); err != nil || profileTenant(t) != "globex" {
		t.Fatalf("--org globex: %v, tenant %q", err, profileTenant(t))
	}

	// Remembered: no prompt needed (the prompt has nothing to read).
	env = withSelf(t, plugin.EnvFromProcess(), f)
	if err := settleOrg(ctx, env, "", answers(""), &out); err != nil || profileTenant(t) != "globex" {
		t.Fatalf("remembered: %v, tenant %q", err, profileTenant(t))
	}

	// Asked on a terminal: "nope" is not an answer, "1" is acme.
	if _, err := plugin.UseOrg(env, ""); err != nil {
		t.Fatal(err)
	}

	env = withSelf(t, plugin.EnvFromProcess(), f)
	p := answers("nope\n1\n")
	if err := settleOrg(ctx, env, "", p, &out); err != nil || profileTenant(t) != "acme" {
		t.Fatalf("asked: %v, tenant %q", err, profileTenant(t))
	}

	if asked := p.out.(*bytes.Buffer).String(); !strings.Contains(asked, "1) acme") || !strings.Contains(asked, "2) globex") {
		t.Fatalf("the prompt said %q", asked)
	}
}

// withSelf points env's id-token command at a script printing f's token.
func withSelf(t *testing.T, env plugin.Env, f *fakeAccounts) plugin.Env {
	t.Helper()
	script := filepath.Join(t.TempDir(), "parley")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho '"+f.idToken+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	env.Self = script
	return env
}

// A directory with no account routes (older statefs, or the scope-seated
// model): login exchanges with the profile's tenant, as before.
func TestLoginWithoutAccountsKeepsTheScopeSeat(t *testing.T) {
	f := &fakeAccounts{accounts: false, mapped: []string{"demo"}}
	env := accountsWorld(t, f, "demo")
	var out bytes.Buffer
	if err := settleOrg(context.Background(), env, "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "acting as demo.ana in tenant demo") || profileTenant(t) != "demo" || strings.Join(f.exchanged, ",") != "demo" {
		t.Fatalf("said %q, tenant %q, exchanged %v", out.String(), profileTenant(t), f.exchanged)
	}

	if strings.Contains(out.String(), "remembered") {
		t.Fatalf("login rewrote the profile: %q", out.String())
	}
}

// Without accounts and several scope seats, the directory's "choose a
// tenant" list is the choice.
func TestLoginWithoutAccountsChoosesAmongScopeSeats(t *testing.T) {
	f := &fakeAccounts{accounts: false, mapped: []string{"demo", "lab"}}
	env := accountsWorld(t, f, "")
	var out bytes.Buffer
	err := settleOrg(context.Background(), env, "", nil, &out)
	if err == nil || !strings.Contains(err.Error(), "demo, lab") {
		t.Fatalf("no prompt: %v", err)
	}

	if err := settleOrg(context.Background(), env, "", answers("lab\n"), &out); err != nil || profileTenant(t) != "lab" {
		t.Fatalf("asked: %v, tenant %q", err, profileTenant(t))
	}
}

// Sign-up closed for an issuer that keys no account: the exchange decides.
func TestLoginWithSignupClosedFallsBackToTheExchange(t *testing.T) {
	f := &fakeAccounts{accounts: true, closed: true, mapped: []string{"demo"}}
	env := accountsWorld(t, f, "")
	var out bytes.Buffer
	if err := settleOrg(context.Background(), env, "", nil, &out); err != nil || !strings.Contains(out.String(), "in tenant demo") {
		t.Fatalf("%v, said %q", err, out.String())
	}
}

// Sign-up by invitation, no account yet: login says how to redeem one,
// exits cleanly, and never tries the exchange; `org join` then works on
// the stored sign-in.
func TestLoginWithSignupByInvitationSaysOrgJoin(t *testing.T) {
	f := &fakeAccounts{accounts: true, closed: true, signup: "invite", invites: map[string]plugin.Org{"pi_good": {Slug: "globex"}}}
	env := accountsWorld(t, f, "")
	ctx := context.Background()
	var out bytes.Buffer
	if err := settleOrg(ctx, env, "", nil, &out); err != nil {
		t.Fatalf("login under invite: %v", err)
	}

	want := "Signed in, but sign-up on this directory is by invitation: run parley --profile sso org join <invitation link or code>\n"
	if out.String() != want {
		t.Fatalf("login said %q, want %q", out.String(), want)
	}

	if len(f.exchanged) != 0 || profileTenant(t) != "" {
		t.Fatalf("exchanges %v, tenant %q", f.exchanged, profileTenant(t))
	}

	env = withSelf(t, plugin.EnvFromProcess(), f)
	if err := orgJoin(ctx, env, []string{"pi_good"}, &out); err != nil {
		t.Fatal(err)
	}

	if profileTenant(t) != "globex" {
		t.Fatalf("after join: tenant %q", profileTenant(t))
	}
}

// Sign-up closed and the exchange seats this person nowhere: login says
// sign-up is closed (not "try again"), whether the directory names the
// policy or is older and names none.
func TestLoginWithSignupClosedAndNoSeatSaysAskAnAdmin(t *testing.T) {
	for _, signup := range []string{"closed", ""} {
		f := &fakeAccounts{accounts: true, closed: true, signup: signup}
		env := accountsWorld(t, f, "")
		var out bytes.Buffer
		err := settleOrg(context.Background(), env, "", nil, &out)
		want := "signed in, but sign-up on this directory is closed: ask an admin for an account"
		if err == nil || err.Error() != want {
			t.Fatalf("signup %q: %v, want %q", signup, err, want)
		}

		if len(f.exchanged) != 1 {
			t.Fatalf("signup %q: exchanges %v, want the one that decides", signup, f.exchanged)
		}
	}
}

// No account routes and no seat: the exchange's refusal is still "try
// again", never a sign-up message.
func TestLoginWithoutAccountsAndNoSeatSaysTryAgain(t *testing.T) {
	f := &fakeAccounts{accounts: false}
	env := accountsWorld(t, f, "")
	var out bytes.Buffer
	err := settleOrg(context.Background(), env, "", nil, &out)
	if err == nil || !strings.Contains(err.Error(), "did not accept the sign-in yet") || strings.Contains(err.Error(), "sign-up") {
		t.Fatalf("no accounts, no seat: %v", err)
	}
}

// The org verbs read a signup_closed refusal the same way.
func TestOrgRefusalNamesTheSignupPolicy(t *testing.T) {
	cases := []struct {
		signup, verb, want string
	}{
		{"invite", "create", "org create: sign-up on this directory is by invitation: run parley --profile sso org join <invitation link or code>"},
		{"closed", "join", "org join: sign-up on this directory is closed: ask an admin for an account"},
		{"", "create", "org create: sign-up on this directory is closed: ask an admin for an account"},
	}

	for _, c := range cases {
		f := &fakeAccounts{accounts: true, closed: true, signup: c.signup}
		env := accountsWorld(t, f, "")
		var out bytes.Buffer
		var err error
		switch c.verb {
		case "create":
			err = orgCreate(context.Background(), env, []string{"Acme"}, &out)
		case "join":
			err = orgJoin(context.Background(), env, []string{"pi_any"}, &out)
		}

		if err == nil || err.Error() != c.want {
			t.Fatalf("%s under %q: %v, want %q", c.verb, c.signup, err, c.want)
		}
	}
}

func TestOrgCreateAndJoin(t *testing.T) {
	f := &fakeAccounts{accounts: true, invites: map[string]plugin.Org{"pi_good": {Slug: "globex", DisplayName: "Globex"}}}
	env := accountsWorld(t, f, "")
	ctx := context.Background()
	var out bytes.Buffer

	if err := orgCreate(ctx, env, []string{"Acme", "--slug", "acme"}, &out); err != nil {
		t.Fatal(err)
	}

	if profileTenant(t) != "acme" || !strings.Contains(out.String(), "created organization acme (Acme); you are its admin") {
		t.Fatalf("create: tenant %q, said %q", profileTenant(t), out.String())
	}

	env = withSelf(t, plugin.EnvFromProcess(), f)
	if err := orgJoin(ctx, env, []string{"http://home.statefs.localhost:8497/join#pi_nope"}, &out); err == nil || !strings.Contains(err.Error(), "no such invitation") {
		t.Fatalf("unknown invitation: %v", err)
	}

	if err := orgJoin(ctx, env, []string{"http://home.statefs.localhost:8497/join#pi_good"}, &out); err != nil {
		t.Fatal(err)
	}

	if profileTenant(t) != "globex" || !strings.Contains(out.String(), "joined organization globex as member") {
		t.Fatalf("join: tenant %q, said %q", profileTenant(t), out.String())
	}

	out.Reset()
	env = withSelf(t, plugin.EnvFromProcess(), f)
	if err := orgList(ctx, env, nil, &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "  acme  (Acme)  admin") || !strings.Contains(out.String(), "* globex  (Globex)  member") {
		t.Fatalf("list said %q", out.String())
	}

	if err := orgUse(ctx, env, []string{"initech"}, &out); err == nil || profileTenant(t) != "globex" {
		t.Fatalf("use initech: %v, tenant %q", err, profileTenant(t))
	}

	if err := orgUse(ctx, env, []string{"acme"}, &out); err != nil || profileTenant(t) != "acme" {
		t.Fatalf("use acme: %v, tenant %q", err, profileTenant(t))
	}
}

// A keypair profile has no account: every org command refuses it and
// leaves its profile.json byte for byte.
func TestOrgRefusesAKeypairProfile(t *testing.T) {
	oidcWorld(t)
	if err := cmdProfile([]string{"create", "keys", "--directory", "http://127.0.0.1:1", "--tenant", "demo", "--network", "loopback"}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PARLEY_PROFILE", "keys")
	before, err := os.ReadFile(profile.PathsFor("keys").Config)
	if err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{"list"}, {"use", "acme"}, {"create", "Acme"}, {"join", "pi_x"}, {"invite"}} {
		if err := cmdOrg(context.Background(), args); err == nil || !strings.Contains(err.Error(), "enrolled key") {
			t.Fatalf("org %v: %v", args, err)
		}
	}

	after, _ := os.ReadFile(profile.PathsFor("keys").Config)
	if !bytes.Equal(before, after) {
		t.Fatal("an org command changed a keypair profile")
	}
}

// Without accounts, a tenant asked for is proven before it is saved: a
// typo leaves the profile where it was.
func TestLoginWithoutAccountsRefusesAnUnprovenOrg(t *testing.T) {
	f := &fakeAccounts{accounts: false, mapped: []string{"demo"}}
	env := accountsWorld(t, f, "demo")
	var out bytes.Buffer
	err := settleOrg(context.Background(), env, "typo", nil, &out)
	if err == nil || !strings.Contains(err.Error(), "the profile keeps demo") || profileTenant(t) != "demo" {
		t.Fatalf("--org typo: %v, tenant %q", err, profileTenant(t))
	}

	if err := orgUse(context.Background(), withSelf(t, plugin.EnvFromProcess(), f), []string{"typo"}, &out); err == nil || profileTenant(t) != "demo" {
		t.Fatalf("org use typo: %v, tenant %q", err, profileTenant(t))
	}
}

// A profile whose STATEFS_TENANT override already names the account's
// organization signs in; one naming another is refused, unchanged.
func TestLoginUnderATenantOverride(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}, {Slug: "globex"}}}
	accountsWorld(t, f, "")
	file, _, err := profile.Load("sso")
	if err != nil {
		t.Fatal(err)
	}

	file.AllowEnvOverride = true
	if err := profile.Save(file); err != nil {
		t.Fatal(err)
	}

	t.Setenv("STATEFS_TENANT", "acme")
	env := withSelf(t, plugin.EnvFromProcess(), f)
	var out bytes.Buffer
	if err := settleOrg(context.Background(), env, "", nil, &out); err != nil || !strings.Contains(out.String(), "in tenant acme") {
		t.Fatalf("override acme: %v, said %q", err, out.String())
	}

	if err := settleOrg(context.Background(), env, "globex", nil, &out); err == nil || !strings.Contains(err.Error(), "STATEFS_TENANT=acme") || profileTenant(t) != "" {
		t.Fatalf("--org globex under the override: %v, tenant %q", err, profileTenant(t))
	}
}

// The organization of a profile is for a person or a script. An agent works
// in another one for its own session only.
func TestAnAgentChoosesTheOrganizationOfItsOwnSession(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}, {Slug: "globex"}}}
	var asked []string
	env := accountsWorldAt(t, f, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		f.ServeHTTP(w, r)
	}), "acme")
	ctx := context.Background()
	var out bytes.Buffer
	agent := func(sid string) plugin.Env {
		t.Setenv("CLAUDE_CODE_SESSION_ID", sid)
		return withSelf(t, plugin.EnvFromProcess(), f)
	}

	env = agent("s-own")
	if err := orgUse(ctx, env, []string{"globex"}, &out); !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), "org use globex --session") || len(asked) != 0 {
		t.Errorf("for the profile: %v, %v", err, asked)
	}

	for _, args := range [][]string{{"create", "Initech"}, {"join", "pi_good"}} {
		if err := cmdOrg(ctx, args); !errors.Is(err, plugin.ErrActAsRefused) {
			t.Errorf("%v: %v", args, err)
		}
	}

	if err := cmdLogin(ctx, []string{"--org", "globex", "--no-guide"}); !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), "--session") {
		t.Errorf("login --org: %v", err)
	}

	if profileTenant(t) != "acme" {
		t.Fatalf("the profile is in %s", profileTenant(t))
	}

	if err := orgUse(ctx, env, []string{"initech", "--session"}, &out); err == nil || strings.Contains(err.Error(), "did not let") || slices.Contains(f.exchanged, "initech") {
		t.Errorf("an organization of nobody: %v", err)
	}

	if err := orgUse(ctx, env, []string{"--session", "globex"}, &out); err != nil || profileTenant(t) != "acme" {
		t.Fatalf("its own session: %v, the profile is in %s", err, profileTenant(t))
	}

	if a, by := plugin.ActingEnvBy(agent("s-own")); a.Tenant != "globex" || by != plugin.PinnedBySessionOrg {
		t.Errorf("its own session acts in %s (%s)", a.Tenant, by)
	}

	c, err := whoamiEnv(agent("s-own"), map[string]bool{}, env.Directory, env.IdentityPath, "acme")
	if err != nil || c.env.Tenant != "globex" || c.org != plugin.PinnedBySessionOrg {
		t.Errorf("whoami: %+v, %v", c, err)
	}

	if h := switchHints(env); !slices.ContainsFunc(h, func(h switchHint) bool { return strings.HasSuffix(h.cmd, "org use <slug> --session") }) {
		t.Errorf("the hint for an agent: %v", h)
	}

	if a, by := plugin.ActingEnvBy(agent("s-other")); a.Tenant != "acme" || by != "" {
		t.Errorf("another session acts in %s (%s)", a.Tenant, by)
	}

	out.Reset()
	if err := runOrg(ctx, agent("s-own"), "list", nil, &out); err != nil || !strings.Contains(out.String(), "* globex") {
		t.Errorf("org list: %v\n%s", err, out.String())
	}

	// The organization of the profile takes the pin away.
	if err := orgUse(ctx, agent("s-own"), []string{"acme", "--session"}, &out); err != nil {
		t.Fatal(err)
	}

	if a, by := plugin.ActingEnvBy(agent("s-own")); a.Tenant != "acme" || by != "" {
		t.Errorf("back: %s (%s)", a.Tenant, by)
	}

	// A script changes the profile, and chooses for a session too.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("PARLEY_SESSION", "s-script")
	script := withSelf(t, plugin.EnvFromProcess(), f)
	if err := orgUse(ctx, script, []string{"globex", "--session"}, &out); err != nil || profileTenant(t) != "acme" {
		t.Errorf("a script, one session: %v", err)
	}

	if err := orgUse(ctx, script, []string{"globex"}, &out); err != nil || profileTenant(t) != "globex" {
		t.Errorf("a script: %v, %s", err, profileTenant(t))
	}
}

// Two organizations of one sign-in keep two records of the seat.
func TestTheSeatOfEachOrganizationHasItsOwnRecord(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}, {Slug: "globex"}}}
	env := accountsWorld(t, f, "acme")
	other := env
	other.Tenant = "globex"
	for _, e := range []plugin.Env{env, other} {
		if _, err := plugin.LearnSeat(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}

	seats, _ := filepath.Glob(filepath.Join(env.DataDir, "oidc-seat*.json"))
	if len(seats) != 2 {
		t.Errorf("records: %v", seats)
	}

	if err := plugin.ForgetSignIn(env); err != nil {
		t.Fatal(err)
	}

	if seats, _ := filepath.Glob(filepath.Join(env.DataDir, "oidc-seat*.json")); len(seats) != 0 {
		t.Errorf("after the sign-out: %v", seats)
	}
}

// A login in an agent session does not choose the organization of the
// profile either, also when the account has only one.
func TestALoginOfAnAgentLeavesTheOrganization(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}}}
	accountsWorld(t, f, "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
	env := withSelf(t, plugin.EnvFromProcess(), f)
	if err := settleOrg(context.Background(), env, "", nil, &bytes.Buffer{}); !errors.Is(err, plugin.ErrActAsRefused) || profileTenant(t) != "" {
		t.Errorf("%v, the profile is in %q", err, profileTenant(t))
	}
}

// A sign-out of a profile that something else uses is the person's.
func TestAnAgentDoesNotSignOutAProfileInUse(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}}}
	accountsWorld(t, f, "acme")
	if err := profile.UseDefault("sso"); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
	if err := cmdLogout(context.Background(), nil); !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), "the machine default") {
		t.Errorf("%v", err)
	}

	if st, err := plugin.SignInStatus(plugin.EnvFromProcess()); err != nil || !st.SignedIn {
		t.Errorf("signed out: %+v, %v", st, err)
	}
}

// The pin of a session holds only what the directory proved, for that session.
func TestTheSessionPinHoldsOnlyWhatIsProved(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}, {Slug: "globex"}}, refused: "globex"}
	accountsWorld(t, f, "")
	if err := errors.Join(profile.UseDefault("sso"), setProfileTenant("acme")); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	var out bytes.Buffer
	agent := func(sid string) plugin.Env {
		t.Setenv("CLAUDE_CODE_SESSION_ID", sid)
		return withSelf(t, plugin.EnvFromProcess(), f)
	}
	in := func(sid string) string { a, _ := plugin.ActingEnvBy(agent(sid)); return a.Tenant }

	// The exchange fails: nothing is saved.
	if err := orgUse(ctx, agent("s-own"), []string{"globex", "--session"}, &out); err == nil || !strings.Contains(err.Error(), "did not let this sign-in act in globex") || in("s-own") != "acme" {
		t.Errorf("the exchange fails: %v, in %s", err, in("s-own"))
	}

	// The directory answers for another organization: nothing is saved.
	f.refused, f.answers = "", "acme"
	if err := orgUse(ctx, agent("s-own"), []string{"globex", "--session"}, &out); err == nil || !strings.Contains(err.Error(), "answered for organization acme, not for globex") || in("s-own") != "acme" {
		t.Errorf("another organization: %v, in %s", err, in("s-own"))
	}

	// PARLEY_SESSION does not move the pin of an agent to another session.
	f.answers = ""
	t.Setenv("PARLEY_SESSION", "s-x")
	err := orgUse(ctx, agent("s-own"), []string{"globex", "--session"}, &out)
	t.Setenv("PARLEY_SESSION", "")
	if err != nil || in("s-own") != "globex" || in("s-x") != "acme" {
		t.Errorf("PARLEY_SESSION: %v, s-own in %s, s-x in %s", err, in("s-own"), in("s-x"))
	}

	// A session id with folders in it.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("PARLEY_SESSION", "../../escape")
	if err := orgUse(ctx, withSelf(t, plugin.EnvFromProcess(), f), []string{"globex", "--session"}, &out); err == nil {
		t.Error("a session id with folders")
	}

	if found, _ := filepath.Glob(filepath.Join(profile.Home(), "*", "escape")); len(found) != 0 {
		t.Errorf("a stray file: %v", found)
	}

	t.Setenv("PARLEY_SESSION", "")

	// status and org invite see the pin.
	var status bytes.Buffer
	statusFacts(ctx, agent("s-own"), &status)
	if !strings.Contains(status.String(), "pinned:     session pin of the organization, globex (the profile's own is acme)") {
		t.Errorf("status:\n%s", status.String())
	}
}

// org invite acts in the organization of the session.
func TestOrgInviteSeesThePinOfTheSession(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}, {Slug: "globex"}}}
	accountsWorld(t, f, "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
	env := withSelf(t, plugin.EnvFromProcess(), f)
	if err := runOrg(context.Background(), env, "invite", nil, io.Discard); err == nil || !strings.Contains(err.Error(), "no organization yet") {
		t.Fatalf("no organization: %v", err)
	}

	if err := orgUse(context.Background(), env, []string{"globex", "--session"}, io.Discard); err != nil {
		t.Fatal(err)
	}

	if err := runOrg(context.Background(), withSelf(t, plugin.EnvFromProcess(), f), "invite", nil, io.Discard); err == nil || strings.Contains(err.Error(), "no organization yet") {
		t.Errorf("with the pin: %v", err)
	}
}

// The first sign-in of a profile with no organization is refused before it
// starts, in an agent session.
func TestAFirstLoginOfAnAgentIsRefusedBeforeTheSignIn(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme"}}}
	var asked []string
	accountsWorldAt(t, f, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		f.ServeHTTP(w, r)
	}), "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
	if err := cmdLogin(context.Background(), []string{"--no-guide"}); !errors.Is(err, plugin.ErrActAsRefused) || len(asked) != 0 {
		t.Errorf("%v; asked %v", err, asked)
	}
}

func setProfileTenant(slug string) error {
	f, _, err := profile.Load("sso")
	if err != nil {
		return err
	}

	f.Tenant = slug
	return profile.Save(f)
}
