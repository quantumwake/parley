package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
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
	switch {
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
