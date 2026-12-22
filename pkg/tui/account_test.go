package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
)

// ssoModel is a model on the ACCOUNTS tab of the oidc profile "sso"
// (never signed in), with acct as its actions.
func ssoModel(t *testing.T, acct Account) model {
	t.Helper()
	identitiesWorld(t)
	t.Setenv("PARLEY_PROFILE", "sso")
	env := plugin.EnvFromProcess()
	if !plugin.UsesOIDC(env) {
		t.Fatal("sso is not an oidc profile")
	}

	acct.Reload = plugin.EnvFromProcess
	m := model{env: env, view: viewIdentities, width: 100, height: 30, acct: acct}.readAccounts()
	for i, r := range m.ids {
		if r.Here {
			m.cursor = i
			break
		}
	}

	return m
}

func key(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

// l signs in: the panel draws the address and the code login was given,
// then what login printed, and the profile is read again.
func TestSignInDrawsTheCodeThenTheOutcome(t *testing.T) {
	approve := make(chan struct{})
	var loggedIn bool
	m := ssoModel(t, Account{Login: func(ctx context.Context, show func(oidcauth.SignInPrompt), out io.Writer) error {
		show(oidcauth.SignInPrompt{Issuer: "http://idp.test", URL: "http://idp.test/device", URLComplete: "http://idp.test/device?user_code=WDJB-MJHT", UserCode: "WDJB-MJHT", Expires: time.Now().Add(10 * time.Minute)})
		<-approve
		loggedIn = true
		fmt.Fprintln(out, "Signed in to http://idp.test as user-7f3a (id_token valid until later).")
		return nil
	}})

	if !strings.Contains(xansi.Strip(m.View()), "signed in     no") {
		t.Fatalf("the screen does not say it is signed out:\n%s", xansi.Strip(m.View()))
	}

	next, wait := m.Update(key("l"))
	m = next.(model)
	next, wait = m.Update(wait())
	m = next.(model)
	view := xansi.Strip(m.View())
	for _, want := range []string{"SIGN IN · http://idp.test", "1. open   http://idp.test/device", "2. enter  WDJB-MJHT", "the code expires in ", "esc cancels"} {
		if !strings.Contains(view, want) {
			t.Fatalf("the panel does not say %q:\n%s", want, view)
		}
	}

	close(approve)
	next, _ = m.Update(wait())
	m = next.(model)
	view = xansi.Strip(m.View())
	if !loggedIn || !strings.Contains(view, "✓ signed in") || !strings.Contains(view, "Signed in to http://idp.test as user-7f3a") {
		t.Fatalf("after approval:\n%s", view)
	}
}

// esc cancels a sign-in that is waiting: login's context ends, and the
// panel says nothing was stored.
func TestEscCancelsASignIn(t *testing.T) {
	ended := make(chan error, 1)
	m := ssoModel(t, Account{Login: func(ctx context.Context, show func(oidcauth.SignInPrompt), out io.Writer) error {
		show(oidcauth.SignInPrompt{URL: "http://idp.test/device", UserCode: "ABCD-EFGH"})
		<-ctx.Done()
		ended <- ctx.Err()
		return ctx.Err()
	}})

	next, wait := m.Update(key("l"))
	m = next.(model)
	next, wait = m.Update(wait())
	m = next.(model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(model)
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("login ended with %v", err)
	}

	next, _ = m.Update(wait())
	if view := xansi.Strip(next.(model).View()); !strings.Contains(view, "cancelled; nothing was stored") {
		t.Fatalf("after esc:\n%s", view)
	}
}

// A refused sign-in says why, whole.
func TestARefusedSignInSaysWhy(t *testing.T) {
	m := ssoModel(t, Account{Login: func(ctx context.Context, show func(oidcauth.SignInPrompt), out io.Writer) error {
		return oidcauth.ErrDenied
	}})

	next, wait := m.Update(key("l"))
	next, _ = next.(model).Update(wait())
	if view := xansi.Strip(next.(model).View()); !strings.Contains(view, "✗ not signed in") || !strings.Contains(view, "sign-in was denied") {
		t.Fatalf("after a refusal:\n%s", view)
	}
}

// x asks first, then signs out through Logout.
func TestSignOutAsksFirst(t *testing.T) {
	calls := 0
	m := ssoModel(t, Account{Logout: func(ctx context.Context, out io.Writer) error {
		calls++
		fmt.Fprintln(out, "Signed out.")
		return nil
	}})

	next, _ := m.Update(key("s"))
	m = next.(model)
	if !strings.Contains(xansi.Strip(m.View()), "y signs out") {
		t.Fatalf("x did not ask:\n%s", xansi.Strip(m.View()))
	}

	next, _ = m.Update(key("n"))
	if m = next.(model); calls != 0 || m.as.confirm {
		t.Fatal("n signed out")
	}

	next, _ = m.Update(key("s"))
	next, cmd := next.(model).Update(key("y"))
	next, _ = next.(model).Update(cmd())
	if calls != 1 || next.(model).flash != "Signed out." {
		t.Fatalf("calls %d, flash %q", calls, next.(model).flash)
	}
}

// o lists the organizations, * on the one in use; enter uses the one
// under the cursor through UseOrg.
func TestOrganizationsAreListedAndSwitched(t *testing.T) {
	var used string
	m := ssoModel(t, Account{
		Orgs: func(ctx context.Context) ([]plugin.Org, error) {
			return []plugin.Org{{Slug: "acme", IsAdmin: true}, {Slug: "globex", DisplayName: "Globex Corp"}}, nil
		},
		UseOrg: func(ctx context.Context, slug string, out io.Writer) error {
			used = slug
			fmt.Fprintf(out, "organization: %s, remembered in profile sso\n", slug)
			return nil
		},
	})
	m.env.Tenant = "acme"

	next, cmd := m.Update(key("o"))
	next, _ = next.(model).Update(cmd())
	m = next.(model)
	view := xansi.Strip(m.View())
	if !strings.Contains(view, "* acme") || !strings.Contains(view, "Globex Corp · member") {
		t.Fatalf("the organizations:\n%s", view)
	}

	next, _ = m.Update(key("j"))
	next, cmd = next.(model).Update(tea.KeyMsg{Type: tea.KeyEnter})
	next, _ = next.(model).Update(cmd())
	if used != "globex" || !strings.Contains(next.(model).flash, "organization: globex") {
		t.Fatalf("used %q, flash %q", used, next.(model).flash)
	}
}

// A keypair profile shows its identity and says how to enrol; the sign-in
// keys do nothing there.
func TestAKeypairProfileSaysHowToEnrol(t *testing.T) {
	env := identitiesWorld(t)
	m := model{env: env, view: viewIdentities, width: 100, height: 60}.readAccounts()
	view := xansi.Strip(m.View())
	for _, want := range []string{"kind (keypair)", "alice", "parley enroll <url>"} {
		if !strings.Contains(view, want) {
			t.Fatalf("the keypair account does not say %q:\n%s", want, view)
		}
	}

	if next, cmd := m.Update(key("l")); cmd != nil || next.(model).as.signIn != nil {
		t.Fatal("l started a sign-in in a keypair profile")
	}
}
