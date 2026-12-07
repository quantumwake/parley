package main

// tuiaccount.go is what `parley tui`'s ACCOUNT screen runs: the very
// functions `parley login`, `parley logout`, `parley org list` and
// `parley org use` run, so the TUI has no second implementation of a
// sign-in, a token or an organization rule.
//
// They act on the profile, as those commands do (plugin.EnvFromProcess,
// read when each runs), never on a pinned identity (acting.go). Where a
// command would ask at the terminal (several organizations at login),
// the TUI passes no prompt: login then says to choose with `org use`,
// which the screen offers (o).

import (
	"context"
	"io"

	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/tui"
)

// tuiAccount is the ACCOUNT screen's actions. profileEnv is the profile's
// env, read when each action runs (plugin.EnvFromProcess; tests pass
// their own).
func tuiAccount(profileEnv func() plugin.Env) tui.Account {
	return tui.Account{
		Login: func(ctx context.Context, show func(oidcauth.SignInPrompt), out io.Writer) error {
			return tuiLogin(ctx, profileEnv(), show, out)
		},
		Logout: func(ctx context.Context, out io.Writer) error { return logout(ctx, profileEnv(), out) },
		Orgs:   func(ctx context.Context) ([]plugin.Org, error) { return orgChoices(ctx, profileEnv()) },
		UseOrg: func(ctx context.Context, slug string, out io.Writer) error {
			env := profileEnv()
			if err := orgProfile(env); err != nil {
				return err
			}

			return orgUse(ctx, env, []string{slug}, out)
		},
		Reload: actingEnv,
	}
}

// tuiLogin is `parley login` with the prompt drawn by the TUI: the
// sign-in address and code go to show (never a token), and what login
// prints for a person goes to out. The browser flow still opens the
// browser; its link is shown too.
func tuiLogin(ctx context.Context, env plugin.Env, show func(oidcauth.SignInPrompt), out io.Writer) error {
	opts := []oidcauth.Option{oidcauth.WithPrompt(io.Discard), oidcauth.WithSignInPrompt(show)}
	return login(ctx, env, opts, "", nil, out)
}

// orgChoices is what `parley org list` lists, as data: the account's
// organizations, or, at a directory without accounts, the seats the
// exchange offers.
func orgChoices(ctx context.Context, env plugin.Env) ([]plugin.Org, error) {
	if err := orgProfile(env); err != nil {
		return nil, err
	}

	acct, err := plugin.ReadAccount(ctx, env)
	if accountless(err) {
		return tenantChoices(ctx, env)
	}

	if err != nil {
		return nil, err
	}

	return acct.Orgs(), nil
}

// tenantChoices is orgListWithoutAccounts as data.
func tenantChoices(ctx context.Context, env plugin.Env) ([]plugin.Org, error) {
	tenants, err := plugin.Tenants(ctx, env)
	if err != nil {
		return nil, err
	}

	orgs := make([]plugin.Org, 0, len(tenants))
	for _, t := range tenants {
		orgs = append(orgs, plugin.Org{Slug: t.Slug, Mapped: true})
	}

	return orgs, nil
}
