package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
)

// The ACCOUNT screen's organization actions are `parley org list` and
// `parley org use`: the same list, the same refusal, the same profile
// change.
func TestTheTUIOrganizationsAreOrgListAndOrgUse(t *testing.T) {
	f := &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme", IsAdmin: true}, {Slug: "globex"}}}
	env := accountsWorld(t, f, "acme")
	acct := tuiAccount(func() plugin.Env { return withSelf(t, plugin.EnvFromProcess(), f) })
	ctx := context.Background()

	orgs, err := acct.Orgs(ctx)
	if err != nil || len(orgs) != 2 || orgs[0].Slug != "acme" || orgs[1].Slug != "globex" {
		t.Fatalf("orgs %+v, %v", orgs, err)
	}

	var listed bytes.Buffer
	if err := orgList(ctx, env, nil, &listed); err != nil || !strings.Contains(listed.String(), "* acme") || !strings.Contains(listed.String(), "globex") {
		t.Fatalf("org list said %q (%v)", listed.String(), err)
	}

	var out bytes.Buffer
	if err := acct.UseOrg(ctx, "initech", &out); err == nil || profileTenant(t) != "acme" {
		t.Fatalf("an org the account is not in: %v, tenant %q", err, profileTenant(t))
	}

	if err := acct.UseOrg(ctx, "globex", &out); err != nil || profileTenant(t) != "globex" {
		t.Fatalf("use globex: %v, tenant %q", err, profileTenant(t))
	}

	if !strings.Contains(out.String(), "organization: globex, remembered in profile sso (was acme)") {
		t.Fatalf("use said %q", out.String())
	}
}

// A keypair profile has no organizations here either: the same refusal
// `parley org` gives.
func TestTheTUIOrganizationsRefuseAKeypairProfile(t *testing.T) {
	isolatedProfiles(t)
	acct := tuiAccount(plugin.EnvFromProcess)
	if _, err := acct.Orgs(context.Background()); err == nil || !strings.Contains(err.Error(), "has no account") {
		t.Fatalf("orgs in a keypair profile: %v", err)
	}

	if err := acct.UseOrg(context.Background(), "acme", &bytes.Buffer{}); err == nil {
		t.Fatal("org use in a keypair profile was not refused")
	}
}
