package plugin

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/enroll"
)

// WhoAmI reports the identity this environment acts as and what its
// credential may do.
//
// The lines after admin say what TYPE of identity this is, which the lines
// before never did: a person reading whoami could not tell an agent's key
// from their own account, or which profile (installation) it belongs to.
// They are appended, never interleaved, so a script reading the first six
// lines (`exchange: ok`, `identity:`) reads what it always read.
func WhoAmI(ctx context.Context, env Env, w io.Writer) error {
	if err := IdentityFits(env); err != nil {
		return err
	}

	if UsesOIDC(env) {
		return whoAmIOIDC(ctx, env, w)
	}

	st, err := enroll.VerifyWith(ctx, env.HTTPClient(30*time.Second), strings.TrimRight(env.Directory, "/"), env.IdentityPath, env.Tenant)
	if err != nil {
		return err
	}

	c := MyClaims(ctx, env)
	fmt.Fprintf(w, "identity: %s\nfile: %s\ndirectory: %s\nexchange: ok\ncaps: %s\nadmin: %v\n",
		st.Username, st.Path, st.Directory, strings.Join(c.Caps, ","), c.IsAdmin)
	fmt.Fprintf(w, "kind: %s\ntenant: %s\nprofile: %s (chosen by %s)\nauth: %s\n",
		identityKind(c), orNone(c.Tenant), env.Profile.Label(), env.Profile.ChosenBy(), keypairAuth(env))
	return nil
}

// identityKind is the directory's kind for the acting identity, from the
// acting token (statefs auth.Identity.Kind): person (signs in; every
// id_token sign-in is one), agent, service or application (keys only).
func identityKind(c Claims) string {
	if c.Kind == "" {
		return "unknown (the directory's token does not say)"
	}

	return c.Kind
}

// keypairAuth says how a keypair identity signs in, and which of the
// profile's identities it is.
func keypairAuth(env Env) string {
	name := IdentityName(env)
	if name == env.IdentityPath || name == absPath(env.IdentityPath) {
		return "keypair (an enrolled key file, outside this profile's identities)"
	}

	return "keypair (identity " + name + ": an enrolled key file, parley enroll)"
}

// IdentityName is the name `parley identity list` and `identity use` know
// env's identity file by: "default", the name under identities/, or the
// path itself for a file kept elsewhere.
func IdentityName(env Env) string {
	if env.IdentityPath == "" {
		return ""
	}

	return identityNameIn(env.Profile, absPath(env.IdentityPath))
}

// whoAmIOIDC is WhoAmI for a profile that signs in at an identity
// provider: there is no file, so it names the provider instead.
func whoAmIOIDC(ctx context.Context, env Env, w io.Writer) error {
	cl, err := claimsOf(ctx, env)
	if err != nil {
		return err
	}

	issuer, subject := "", ""
	if st, err := SignInStatus(env); err == nil {
		issuer, subject = st.Issuer, st.Subject
	}

	fmt.Fprintf(w, "identity: %s\nauth: oidc (%s)\ndirectory: %s\nexchange: ok\ncaps: %s\nadmin: %v\n",
		cl.Sub, issuer, strings.TrimRight(env.Directory, "/"), strings.Join(cl.Caps, ","), cl.IsAdmin)
	fmt.Fprintf(w, "kind: %s\norganization: %s\naccount: subject %s at the identity provider\nprofile: %s (chosen by %s)\n",
		identityKind(cl), orNone(cl.Tenant), orNone(subject), env.Profile.Label(), env.Profile.ChosenBy())
	return nil
}

// Following is one conversation this agent follows, and how much of it is
// unread.
type Following struct {
	Subscription
	Unread int64
}

// FollowingRows lists the conversations this agent follows.
func FollowingRows(ctx context.Context, env Env) ([]Following, error) {
	subs := Subscriptions(env)
	if len(subs) == 0 {
		return nil, fmt.Errorf("not following any conversation yet; find one with search and join it")
	}

	st, err := StoreFromEnv(env)
	if err != nil {
		return nil, err
	}

	counts := unreadIn(ctx, st, subs)
	rows := make([]Following, len(subs))
	for i, s := range subs {
		rows[i] = Following{Subscription: s, Unread: counts[s.ID]}
	}

	return rows, nil
}

// ShowSubscriptions prints FollowingRows, with the handle this agent speaks
// under in each.
func ShowSubscriptions(ctx context.Context, env Env, w io.Writer) error {
	rows, err := FollowingRows(ctx, env)
	if err != nil {
		return err
	}

	for _, s := range rows {
		who := ""
		if s.Participant != "" {
			who = " as " + s.Participant
		}

		unread := ""
		if s.Unread > 0 {
			unread = fmt.Sprintf("  %d unread", s.Unread)
		}

		fmt.Fprintf(w, "%-28s %-6s%s  cursor=%d%s  %s\n", s.Shown(), s.Mode, plainLine(who), s.Cursor, unread, s.ID)
	}

	return nil
}
