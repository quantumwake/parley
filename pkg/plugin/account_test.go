package plugin

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/profile"
)

func TestPickOrg(t *testing.T) {
	cases := []struct {
		name             string
		slugs            []string
		asked, current   string
		want             string
		pick             Pick
		wantErrSubstring string
	}{
		{name: "none", pick: PickNone},
		{name: "one", slugs: []string{"acme"}, want: "acme", pick: PickOne},
		{name: "one, the profile named another", slugs: []string{"acme"}, current: "demo", want: "acme", pick: PickOne},
		{name: "several, nothing chosen", slugs: []string{"acme", "globex"}, pick: PickAsk},
		{name: "several, the profile remembers one", slugs: []string{"acme", "globex"}, current: "globex", want: "globex", pick: PickOne},
		{name: "several, the remembered one is gone", slugs: []string{"acme", "globex"}, current: "demo", pick: PickAsk},
		{name: "asked beats remembered", slugs: []string{"acme", "globex"}, asked: "acme", current: "globex", want: "acme", pick: PickOne},
		{name: "asked for one it is not in", slugs: []string{"acme"}, asked: "initech", wantErrSubstring: `no seat in organization "initech" (its organizations: acme)`},
		{name: "asked with none at all", asked: "acme", wantErrSubstring: "it holds none"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, pick, err := PickOrg(c.slugs, c.asked, c.current)
			if c.wantErrSubstring != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErrSubstring) {
					t.Fatalf("err %v, want %q", err, c.wantErrSubstring)
				}
				return
			}

			if err != nil || got != c.want || pick != c.pick {
				t.Fatalf("PickOrg = %q, %v, %v; want %q, %v", got, pick, err, c.want, c.pick)
			}
		})
	}
}

func TestParseInvitation(t *testing.T) {
	good := map[string]string{
		"pi_abc-DEF_123": "pi_abc-DEF_123",
		"  pi_abc \n":    "pi_abc",
		"http://home.statefs.localhost:8497/join#pi_abc": "pi_abc",
		"https://home.example.test/join#  pi_abc  ":      "pi_abc",
		"home.statefs.localhost/join#pi_xyz":             "pi_xyz",
	}
	for in, want := range good {
		if got, err := ParseInvitation(in); err != nil || got != want {
			t.Errorf("ParseInvitation(%q) = %q, %v; want %q", in, got, err, want)
		}
	}

	for _, in := range []string{"", "   ", "http://home.statefs.localhost/join", "http://home.x/join#", "pi_a b", "pi_a#", "a;b"} {
		if got, err := ParseInvitation(in); err == nil {
			t.Errorf("ParseInvitation(%q) = %q, want a refusal", in, got)
		}
	}
}

func TestConsoleURL(t *testing.T) {
	cases := map[string]string{
		"http://directory.statefs.localhost:8497": "http://home.statefs.localhost:8497",
		"https://directory.example.test":          "https://home.example.test",
		"http://127.0.0.1:30080":                  "",
		"":                                        "",
	}
	for dir, want := range cases {
		env := Env{Directory: dir}
		if got := ConsoleURL(env); got != want {
			t.Errorf("ConsoleURL(%q) = %q, want %q", dir, got, want)
		}
	}

	if got := JoinLink(Env{Directory: "http://directory.statefs.localhost:8497"}, "pi_x"); got != "http://home.statefs.localhost:8497/join#pi_x" {
		t.Fatalf("JoinLink = %q", got)
	}
}

func TestAccountOrgsMergesMappedSeats(t *testing.T) {
	a := Account{Tenants: []Org{{Slug: "zeta", IsAdmin: true}, {Slug: "acme"}}, MappedTenants: []string{"demo", "acme"}}
	got := a.Orgs()
	if strings.Join(Slugs(got), ",") != "acme,demo,zeta" {
		t.Fatalf("orgs %v", Slugs(got))
	}

	if got[0].Mapped || !got[1].Mapped || got[2].Mapped || !got[2].IsAdmin {
		t.Fatalf("mapped flags %+v", got)
	}
}

// A directory without the routes, or with accounts off, is ErrNoAccounts;
// a coded refusal stays the directory's answer, with its code.
func TestRefusalReadsTheDirectory(t *testing.T) {
	if err := refusal(http.StatusNotFound, []byte("404 page not found\n")); !errors.Is(err, ErrNoAccounts) {
		t.Fatalf("uncoded 404: %v", err)
	}

	if err := refusal(http.StatusMethodNotAllowed, nil); !errors.Is(err, ErrNoAccounts) {
		t.Fatalf("405: %v", err)
	}

	if err := refusal(http.StatusServiceUnavailable, []byte(`{"error":"accounts are not enabled","code":"accounts_disabled"}`)); !errors.Is(err, ErrNoAccounts) {
		t.Fatalf("accounts_disabled: %v", err)
	}

	err := refusal(http.StatusNotFound, []byte(`{"error":"no such invitation","code":"invitation_not_found"}`))
	if errors.Is(err, ErrNoAccounts) || DirectoryCode(err) != "invitation_not_found" || !strings.Contains(err.Error(), "no such invitation") {
		t.Fatalf("coded 404: %v", err)
	}

	err = refusal(http.StatusForbidden, []byte(`{"error":"sign-up is by invitation","code":"signup_closed","signup":"invite"}`))
	if DirectoryCode(err) != "signup_closed" || DirectorySignup(err) != "invite" {
		t.Fatalf("signup_closed under invite: %v (signup %q)", err, DirectorySignup(err))
	}

	if DirectorySignup(errors.New("not a refusal")) != "" {
		t.Fatal("a plain error names no sign-up policy")
	}

	if !NoSeat(refusal(http.StatusForbidden, []byte(`{"error":"signed in, but","code":"no_seat"}`))) {
		t.Fatal("no_seat from an account route")
	}

	if !NoSeat(errors.New(`token exchange: HTTP 403: {"code":"no_seat","error":"signed in, but this account holds no seat yet"}`)) {
		t.Fatal("no_seat flattened by the exchange")
	}

	if NoSeat(nil) || NoSeat(errors.New("token exchange: HTTP 401")) {
		t.Fatal("NoSeat on something else")
	}
}

// UseOrg remembers the organization in profile.json and forgets the seat
// and the caches learned in the last one; a keypair profile is refused
// and left as it was.
func TestUseOrgRemembersAndForgets(t *testing.T) {
	profileWorld(t)
	oidcProfile(t, "sso", "http://127.0.0.1:1")
	env := EnvFromProcess()
	env.Self = "/the/caller/parley"
	for _, p := range []string{seatPath(env), filepath.Join(env.DataDir, "cache", "x")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	next, err := UseOrg(env, "acme")
	if err != nil {
		t.Fatal(err)
	}

	f, _, err := profile.Load("sso")
	if err != nil || f.Tenant != "acme" || next.Tenant != "acme" || next.Self != env.Self {
		t.Fatalf("after UseOrg: file tenant %q, env tenant %q, self %q, %v", f.Tenant, next.Tenant, next.Self, err)
	}

	if f.Auth.Kind != profile.AuthOIDC || f.Auth.Issuer != testIssuer || f.Directory != "http://127.0.0.1:1" {
		t.Fatalf("UseOrg changed more than the tenant: %+v", f)
	}

	for _, p := range []string{seatPath(env), filepath.Join(env.DataDir, "cache")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s survived a change of organization", p)
		}
	}

	makeProfile(t, "keys", "http://127.0.0.1:1", func(f *profile.File) { f.Tenant = "demo" })
	t.Setenv("PARLEY_PROFILE", "keys")
	keys := EnvFromProcess()
	if _, err := UseOrg(keys, "acme"); err == nil {
		t.Fatal("UseOrg changed a keypair profile")
	}

	if f, _, _ := profile.Load("keys"); f.Tenant != "demo" {
		t.Fatalf("keypair profile tenant now %q", f.Tenant)
	}
}
