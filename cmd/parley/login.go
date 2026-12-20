package main

// login.go is the oidc auth kind's commands: `parley login`, `parley
// logout`, `parley auth status` and `parley auth id-token`.
//
// A profile with auth kind oidc (pkg/profile) signs in at an OpenID Connect
// identity provider instead of enrolling a key:
//
//	parley profile create kind --directory http://directory.statefs.localhost:8494 \
//	    --network loopback --auth oidc --issuer http://idp.statefs.localhost:8494 --client-id parley --flow device
//	parley --profile kind login        # a person approves once, in a browser or with a code
//	parley --profile kind post c --text hi
//
// At a directory with accounts (statefs RFC-0031) the sign-in is an
// account, and login then settles the organization it acts in (org.go):
// the only one, the one the profile's tenant remembers, --org, or a
// prompt; with none it says how to create or join one. At a directory
// that seats people by the provider's claims instead, login exchanges
// with the profile's tenant exactly as before.
//
// Every statefs exchange in that profile asks for a current id_token in this
// process (plugin.Credentials), from tokens/oidc.json, refreshing it under a
// lock when it is about to expire. It never signs in: with no usable sign-in
// it says to run `parley login`, because it runs under hooks and waits where
// nobody is at the keyboard. `parley auth id-token` prints the same token for
// the statefs CLI (STATEFS_ID_TOKEN_COMMAND), and not in an agent session.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
)

// cmdLogin is `parley login`: run the profile's flow, store the sign-in,
// then settle the organization it acts in (settleOrg) and learn its seat.
func cmdLogin(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	noBrowser := fs.Bool("no-browser", false, "print the sign-in link instead of opening a browser (flow pkce_loopback)")
	org := fs.String("org", "", "the organization (tenant slug) to act in when the account holds several; remembered in the profile")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if fs.NArg() > 0 {
		return fmt.Errorf("login: unexpected %q", fs.Arg(0))
	}

	opts := []oidcauth.Option{oidcauth.WithPrompt(os.Stderr)}
	if *noBrowser {
		opts = append(opts, oidcauth.WithOpener(func(string) error { return errors.New("--no-browser") }))
	}

	env := plugin.EnvFromProcess()
	if err := login(ctx, env, opts, strings.TrimSpace(*org), promptFromTerminal(), os.Stdout); err != nil {
		return err
	}

	if p := newPrinter(os.Stdout); p.Styled() {
		prefix := parleyCmd(env)
		p.Next(
			termui.S(prefix+" whoami", "check the account, the organization and what chose them"),
			termui.S(prefix+" org list", "the organizations this account is in"),
			scopeStep(),
		)
	}

	return nil
}

// login is `parley login` after its flags, and the TUI's sign-in
// (tuiAccount): run the profile's flow, store the sign-in, forget what
// the last one left, then settle the organization.
func login(ctx context.Context, env plugin.Env, opts []oidcauth.Option, org string, p *prompt, out io.Writer) error {
	c, err := plugin.OIDCClient(env, opts...)
	if err != nil {
		return err
	}

	if err := runLogin(ctx, c, out); err != nil {
		return err
	}

	// Whatever the last sign-in left (its seat, its tickets) may be
	// someone else's.
	if err := plugin.ForgetSignIn(env); err != nil {
		return err
	}

	return settleOrg(ctx, env, org, p, out)
}

// runLogin runs the sign-in flow and says who signed in: as
// oidcauth.RunLogin always did on a pipe, and as a success line with its
// fields on a terminal.
func runLogin(ctx context.Context, c *oidcauth.Client, out io.Writer) error {
	p := newPrinter(out)
	if !p.Styled() {
		return oidcauth.RunLogin(ctx, c, out)
	}

	id, err := c.Login(ctx)
	if err != nil {
		return err
	}

	p.Success("Signed in as %s", id.Subject)
	p.Fields(
		termui.F("provider", id.Issuer),
		termui.F("id_token until", id.Expiry.Local().Format(time.RFC3339)),
	)
	return nil
}

// cmdLogout is `parley logout`: forget the sign-in, revoking it at the
// provider when it can.
func cmdLogout(ctx context.Context, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("logout: unexpected %q", args[0])
	}

	return logout(ctx, plugin.EnvFromProcess(), os.Stdout)
}

// logout is `parley logout`, and the TUI's sign-out.
func logout(ctx context.Context, env plugin.Env, out io.Writer) error {
	c, err := plugin.OIDCClient(env)
	if err != nil {
		return err
	}

	if err := oidcauth.RunLogout(ctx, c, out); err != nil {
		return err
	}

	return plugin.ForgetSignIn(env)
}

// cmdAuth is `parley auth status|login|logout`; id-token is dispatched by
// main, which exits with its code.
func cmdAuth(ctx context.Context, args []string) error {
	sub := "status"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}

	switch sub {
	case "status":
		return authStatus(os.Stdout, plugin.EnvFromProcess())
	case "login":
		return cmdLogin(ctx, args)
	case "logout":
		return cmdLogout(ctx, args)
	}

	return fmt.Errorf("auth: unknown subcommand %q (status, login, logout, id-token)", sub)
}

// cmdIDToken is `parley auth id-token`, for the statefs CLI. Exactly one token
// on stdout and exit 0, or nothing on stdout, one line on stderr and a
// non-zero exit. It never signs in.
//
// An agent session is refused: the token is the person's whole sign-in, and
// what a command prints there goes into the transcript. The exit is not 3:
// the sign-in is not lost, and nobody must sign in again.
//
// It does not ask for a terminal, as `parley agent create` does: a person's own
// notebook, editor or scheduled job runs a statefs client with none.
func cmdIDToken(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintf(stderr, "parley auth id-token: unexpected %q (the profile is --profile NAME)\n", args[0])
		return oidcauth.ExitFailure
	}

	if host := plugin.AgentHost(); host != "" {
		fmt.Fprintf(stderr, "parley auth id-token: refused in an agent session (%s): it prints the sign-in of a person. parley itself does not need it. The statefs command line needs a key of its own here: ask the person to run `parley agent create <name>`, then set STATEFS_KEY_FILE to the identity file that it names, and unset STATEFS_ID_TOKEN_COMMAND, which wins over the key file\n", host)
		return oidcauth.ExitFailure
	}

	env := plugin.EnvFromProcess()
	c, err := plugin.OIDCClient(env, oidcauth.WithPrompt(io.Discard), oidcauth.WithOpener(refuseBrowser))
	if err != nil {
		fmt.Fprintln(stderr, "parley auth id-token:", err)
		return oidcauth.ExitFailure
	}

	return oidcauth.RunIDToken(ctx, c, stdout, stderr, plugin.LoginHint(env))
}

// refuseBrowser is the opener for a command that must never sign in.
func refuseBrowser(string) error { return errors.New("parley auth id-token never opens a browser") }

// authStatus prints the profile's auth kind and sign-in state. Never a
// token.
func authStatus(w io.Writer, env plugin.Env) error {
	if env.Refused != nil {
		return env.Refused
	}

	fmt.Fprintf(w, "profile:    %s\n", env.Profile.Label())
	fmt.Fprintf(w, "auth:       %s\n", plugin.AuthKind(env))
	if !plugin.UsesOIDC(env) {
		fmt.Fprintf(w, "identity:   %s\n", orNone(env.IdentityPath))
		return nil
	}

	cfg, err := env.Profile.File.OIDC()
	if err != nil {
		return err
	}

	flow := string(cfg.Flow)
	if flow == "" {
		flow = string(oidcauth.FlowPKCELoopback)
	}

	fmt.Fprintf(w, "issuer:     %s\nclient_id:  %s\nflow:       %s\n", cfg.Issuer, cfg.ClientID, flow)
	fmt.Fprintf(w, "signed in:  %s\n", signInLine(env))
	return nil
}

// signInLine is the sign-in state in one line, for auth status, status and
// config.
func signInLine(env plugin.Env) string {
	st, err := plugin.SignInStatus(env)
	switch {
	case err != nil:
		return "unreadable (" + err.Error() + ")"
	case !st.SignedIn:
		return "no (run: " + plugin.LoginHint(env) + ")"
	}

	who := st.Subject
	if st.Username != "" {
		who = st.Username + " (subject " + st.Subject + ")"
	}

	until := "id_token expired " + st.Expiry.Local().Format(time.RFC3339)
	if time.Until(st.Expiry) > 0 {
		until = "id_token until " + st.Expiry.Local().Format(time.RFC3339)
	}

	refresh := "no refresh token: sign in again when it expires"
	if st.CanRefresh {
		refresh = "refreshes unattended"
	}

	return fmt.Sprintf("yes, as %s; %s; %s", who, until, refresh)
}
