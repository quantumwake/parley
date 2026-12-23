package plugin

// signinonce.go is a person's sign-in that this machine does not keep: the
// door that `parley agent create --sign-in-once` uses.
//
// Problem: a person, often an admin, sets up a machine that runs only
// agents. To make an agent's seat and key from their sign-in, they had to
// sign in with a profile first, and that profile kept their refresh token
// on the machine after the agent was made. Whoever gets that machine gets
// the person's sign-in too. The other door, an enrollment URL, opens more
// than one agent's seat.
//
// Decision: the same sign-in (pkg/oidcauth, the profile's flows and
// checks) in memory (oidcauth.NewInMemory). The Env it answers acts as the
// person at the directory for this process only: its statefs credentials
// are an in-process id-token source, never `parley auth id-token`, so no
// other process can use it, and its profile exists only in memory. No
// profile directory, no tokens/, no seat record, no ticket cache.
// EndSignInOnce revokes the refresh token at the provider when it can, and
// drops the tokens.

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/profile"
)

// OnceProfile is the name that the profile of a sign-in in memory has. It
// is not a valid profile name, so it never names a profile on disk.
const OnceProfile = "(sign-in once)"

// SignInOnce signs a person in at the provider of f, in memory, and answers
// the Env that acts as them. f is a person's profile (auth oidc) that is
// never saved: its directory, tenant, network and sign-in provider. The
// caller ends it with EndSignInOnce, also after a failure.
func SignInOnce(ctx context.Context, f profile.File, opts ...oidcauth.Option) (Env, oidcauth.Identity, error) {
	if !f.UsesOIDC() {
		return Env{}, oidcauth.Identity{}, errors.New("a sign-in once needs a sign-in provider (auth oidc)")
	}

	cfg, err := f.OIDC()
	if err != nil {
		return Env{}, oidcauth.Identity{}, err
	}

	f.Name = OnceProfile
	env := Env{Directory: f.Directory, Tenant: f.Tenant, Profile: Profile{Name: OnceProfile, File: f}}
	env.Self, _ = os.Executable()
	base := []oidcauth.Option{oidcauth.WithHTTPClient(env.HTTPClient(30 * time.Second)), oidcauth.WithLoopbackPinned()}
	c, err := oidcauth.NewInMemory(cfg, append(base, opts...)...)
	if err != nil {
		return Env{}, oidcauth.Identity{}, err
	}

	id, err := c.Login(ctx)
	if err != nil {
		return Env{}, oidcauth.Identity{}, err
	}

	env.once = c
	return env, id, nil
}

// SignedInOnce says that env is a sign-in in memory (SignInOnce).
func SignedInOnce(env Env) bool { return env.once != nil }

// endOnceTime bounds the revocation. It goes on after Ctrl+C.
const endOnceTime = 15 * time.Second

// EndSignInOnce ends a sign-in in memory: the refresh token is revoked at
// the provider when the provider can do that, and the tokens are dropped.
// It answers the provider's refusal, only for the caller to mention: the
// tokens are dropped in any case. An env of a profile is left as it is.
func EndSignInOnce(ctx context.Context, env Env) error {
	if env.once == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endOnceTime)
	defer cancel()
	revokeErr, _ := env.once.Logout(ctx) // in memory, dropping cannot fail
	return revokeErr
}
