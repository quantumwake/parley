package plugin

// oidc.go is the oidc auth kind (pkg/profile AuthOIDC) in the running
// process: how a profile that signs in at an identity provider builds its
// statefs credentials, knows who it is, and says it is not signed in.
//
// In plain words: a keypair profile hands the statefs client its identity
// file. An oidc profile has no file; it hands the client a tokenSource, which
// the client asks on every token exchange, in this process, for the profile's
// current id_token (pkg/oidcauth refreshes it, under a lock, with the refresh
// token `parley login` stored). No other process is started and the token is
// printed nowhere. The directory caps every acting token at that id_token's
// exp, so a long `parley wait` keeps working for as long as the refresh token
// does, and ends with "sign in again" when it stops.
//
// The username the directory gives an IdP identity is chosen by the
// directory (acct-<who>-<hash> for an account, RFC-0031; <tenant>.<user>
// for a seat the provider's claims give), so it is
// learned from the acting token after `parley login` and kept in the
// profile's data/oidc-seat.json, bound to the sign-in's issuer and
// subject. A different sign-in in the same profile never inherits it.
//
// Every key-only path refuses or steps aside for an oidc profile: enroll
// (IdP identities hold no durable credential), identity pins, statefs.ai's
// signed agent routes (profile validation refuses the block).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	sfs "github.com/quantumwake/statefs/client"

	"github.com/quantumwake/parley/pkg/oidcauth"
)

// ErrOIDCEnroll is `parley enroll` in a profile that signs in at an
// identity provider: the directory refuses durable credentials for
// IdP-only identities, so there is no key to enroll.
var ErrOIDCEnroll = errors.New("this profile signs in with `parley login`; IdP identities don't enroll keys")

// KeyOnly refuses an input that names an identity file (--identity,
// `identity use`, use_identity) in a profile that has none, rather than
// ignoring it; nil in a keypair profile.
func KeyOnly(env Env, what string) error {
	if !UsesOIDC(env) {
		return nil
	}

	return fmt.Errorf("profile %s signs in with `parley login` and has no identity files, so %s does not apply; it acts as its one sign-in", env.Profile.Name, what)
}

// UsesOIDC reports whether env's profile signs in at an identity provider.
func UsesOIDC(env Env) bool { return env.Profile.File.UsesOIDC() }

// AuthKind is env's auth kind as a person reads it: "keypair" or "oidc".
func AuthKind(env Env) string {
	if UsesOIDC(env) {
		return "oidc"
	}

	return "keypair"
}

// LoginHint is the command that signs env's profile in.
func LoginHint(env Env) string { return "parley login --profile " + env.Profile.Name }

// OIDCClient is env's profile sign-in. Discovery, token, device and
// revocation requests go through the profile's fenced client, so a
// loopback profile reaches a loopback provider only.
func OIDCClient(env Env, opts ...oidcauth.Option) (*oidcauth.Client, error) {
	if env.Refused != nil {
		return nil, env.Refused
	}

	if env.once != nil {
		return env.once, nil // a sign-in in memory has no profile directory
	}

	if !UsesOIDC(env) {
		return nil, fmt.Errorf("profile %s signs in with an enrolled key (auth keypair), not `parley login`", env.Profile.Label())
	}

	cfg, err := env.Profile.File.OIDC()
	if err != nil {
		return nil, err
	}

	// The fenced client dials names under .localhost at loopback under
	// every policy (netfence.PinnedLoopback), so it is pinned.
	base := []oidcauth.Option{oidcauth.WithHTTPClient(env.HTTPClient(30 * time.Second)), oidcauth.WithLoopbackPinned()}
	return oidcauth.New(cfg, env.Profile.Paths.Root, append(base, opts...)...)
}

// Credentials is the authenticator the statefs client exchanges for env:
// the identity file for a keypair profile, the sign-in for an oidc one. It
// never falls back to the SDK's own environment ladder.
func Credentials(env Env) sfs.Credentials {
	if !UsesOIDC(env) {
		return sfs.Credentials{KeyFile: env.IdentityPath, Tenant: env.Tenant}
	}

	if env.once != nil {
		return sfs.Credentials{IDTokenSource: env.once, Tenant: env.Tenant} // in this process only
	}

	return sfs.Credentials{IDTokenSource: tokenSource{env}, Tenant: env.Tenant}
}

// tokenSource answers env's current id_token to the statefs client. It never
// signs in: nobody is at the keyboard of a hook or a wait.
type tokenSource struct{ env Env }

func (s tokenSource) IDToken(ctx context.Context) (string, error) {
	c, err := OIDCClient(s.env, oidcauth.WithPrompt(io.Discard), oidcauth.WithOpener(noBrowser))
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, oidcauth.IDTokenTimeout)
	defer cancel()
	token, err := c.IDToken(ctx)
	if errors.Is(err, oidcauth.ErrSignInRequired) {
		return "", fmt.Errorf("%w; run: %s", err, LoginHint(s.env))
	}

	return token, err
}

// CacheKey names the sign-in for the client's ticket cache, which processes
// share: the profile, and who is signed in to it now.
func (s tokenSource) CacheKey() string {
	return s.env.Profile.Paths.Root + "\x00" + cacheScope(s.env)
}

func noBrowser(string) error { return errors.New("only `parley login` opens a browser") }

// HasCredential reports whether env names something to sign in with: an
// identity file, or an oidc profile (SignedIn says whether it is).
func HasCredential(env Env) bool { return UsesOIDC(env) || env.IdentityPath != "" }

// RequireSignIn refuses an oidc profile that holds no sign-in, before
// anything is sent; nil for every other profile. It reads the profile's
// token store only: an expired id_token with a refresh token is signed in.
func RequireSignIn(env Env) error {
	if !UsesOIDC(env) {
		return nil
	}

	st, err := oidcStatus(env)
	if err != nil {
		return err
	}

	if !st.SignedIn {
		return fmt.Errorf("%w: profile %s is not signed in; run: %s", oidcauth.ErrSignInRequired, env.Profile.Name, LoginHint(env))
	}

	return nil
}

// SignInNeeded says whether only a new `parley login` helps env's profile: it
// holds no sign-in, or the provider ended it. It renews an id_token that is
// about to expire, as every command does.
func SignInNeeded(ctx context.Context, env Env) (bool, error) {
	c, err := OIDCClient(env)
	if err != nil {
		return false, err
	}

	if _, err = c.IDToken(ctx); SignInLost(err) {
		return true, nil
	}

	return false, err
}

// SignInLost reports an error that only a new `parley login` fixes: the
// profile holds no sign-in (never made, `parley logout`, or the provider
// refused it), also once the error was flattened to text.
func SignInLost(err error) bool {
	if err == nil {
		return false
	}

	return errors.Is(err, oidcauth.ErrSignInRequired) || strings.Contains(err.Error(), oidcauth.ErrSignInRequired.Error())
}

// ErrSignInChanged is a store built for one sign-in finding another in the
// profile: someone ran `parley login` as a different person while it was
// running. It stops rather than carry on as the new person unannounced.
var ErrSignInChanged = errors.New("parley: the profile's sign-in changed")

// SignInChanged reports ErrSignInChanged, also once flattened to text.
func SignInChanged(err error) bool {
	return err != nil && (errors.Is(err, ErrSignInChanged) || strings.Contains(err.Error(), ErrSignInChanged.Error()))
}

// IDTokenTransient reports an id_token that was not there for a reason a
// retry can fix: it ran out of time (a slow or unreachable provider during
// a refresh), or another process held the refresh lock too long.
func IDTokenTransient(err error) bool {
	if err == nil {
		return false
	}

	msg := err.Error()
	return strings.Contains(msg, "id token source: ") &&
		(strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, oidcauth.ErrBusy.Error()))
}

// SignInLine is the one line a hook or a wait says when err is a lost or
// changed sign-in, and "" otherwise.
func SignInLine(env Env, err error) string {
	name := env.Profile.Name
	switch {
	case SignInChanged(err):
		return fmt.Sprintf("parley: profile %s is now signed in as someone else than when this started; start it again (`parley wait`) to act as the new sign-in", name)
	case !SignInLost(err):
		return ""
	case strings.Contains(err.Error(), "invalid_grant"):
		return fmt.Sprintf("parley: profile %s is not signed in: the identity provider refused the sign-in; ask the user to run `%s`", name, LoginHint(env))
	}

	return fmt.Sprintf("parley: profile %s is not signed in; ask the user to run `%s`", name, LoginHint(env))
}

// signInFailure is a wait's exit error when any failure is a lost or
// changed sign-in: one line, not a list of refused conversations, and a
// lost sign-in still exits 3 (SignInLost).
func signInFailure(env Env, failed map[string]error, report []string) error {
	for _, name := range report {
		err := failed[name]
		line := SignInLine(env, err)
		if line == "" {
			continue
		}

		if SignInLost(err) {
			return fmt.Errorf("%s (%w)", line, oidcauth.ErrSignInRequired)
		}

		return fmt.Errorf("%s (%w)", line, ErrSignInChanged)
	}

	return nil
}

// oidcStatus is the sign-in as the token store has it (no network).
func oidcStatus(env Env) (oidcauth.Status, error) {
	c, err := OIDCClient(env)
	if err != nil {
		return oidcauth.Status{}, err
	}

	return c.Status()
}

// OIDCStatus is what `parley auth status` and `parley status` show: never
// a token.
type OIDCStatus struct {
	oidcauth.Status
	Username string // the directory's name for this sign-in, once learned
}

// SignInStatus reads env's sign-in without touching the network.
func SignInStatus(env Env) (OIDCStatus, error) {
	st, err := oidcStatus(env)
	if err != nil {
		return OIDCStatus{}, err
	}

	return OIDCStatus{Status: st, Username: seatUsername(env, st)}, nil
}

// oidcSeat is the directory's answer for one sign-in: data/oidc-seat.json.
// It holds for that issuer and subject at that directory and configured
// tenant only; anything else is another seat, to be learned again.
type oidcSeat struct {
	Issuer    string `json:"issuer"`
	Subject   string `json:"subject"`
	Directory string `json:"directory"`
	Tenant    string `json:"tenant,omitempty"` // the tenant the profile asked for ("" = the identity's default)
	Acting    string `json:"acting_tenant,omitempty"`
	Username  string `json:"username"`
}

func seatPath(env Env) string {
	// A session in another organization keeps its own record, so the two do
	// not take turns to learn theirs.
	if t := env.Tenant; t != "" && t != env.Profile.File.Tenant && env.Profile.Named() {
		sum := sha256.Sum256([]byte(t))
		return filepath.Join(env.DataDir, "oidc-seat-"+hex.EncodeToString(sum[:8])+".json")
	}

	return filepath.Join(env.DataDir, "oidc-seat.json")
}

// seatUsername is the username recorded for st's sign-in in env, or ""
// when none is recorded or the record belongs to another seat.
func seatUsername(env Env, st oidcauth.Status) string {
	if !st.SignedIn {
		return ""
	}

	b, err := os.ReadFile(seatPath(env))
	if err != nil {
		return ""
	}

	var s oidcSeat
	if json.Unmarshal(b, &s) != nil || s.Issuer != st.Issuer || s.Subject != st.Subject ||
		!SameDirectory(s.Directory, env.Directory) || s.Tenant != env.Tenant {
		return ""
	}

	return s.Username
}

// oidcUsername is authorOf for an oidc profile.
func oidcUsername(env Env) string {
	st, err := oidcStatus(env)
	if err != nil {
		return ""
	}

	return seatUsername(env, st)
}

// sameSignIn reports whether two reads of the store are one sign-in.
func sameSignIn(a, b oidcauth.Status) bool {
	return a.SignedIn && b.SignedIn && a.Issuer == b.Issuer && a.Subject == b.Subject
}

// recordSeat keeps the directory's username for a sign-in, from an acting
// token minted for it. before is the store as read before the exchange;
// the store is read again after it, and a sign-in that changed in between
// (a concurrent `parley login` as someone else) records nothing, so B's
// subject is never bound to A's name. Best effort: a failure leaves the
// username to be learned on the next exchange.
func recordSeat(env Env, before oidcauth.Status, cl Claims) {
	if !UsesOIDC(env) || cl.Sub == "" {
		return
	}

	after, err := oidcStatus(env)
	if err != nil || !sameSignIn(before, after) || seatUsername(env, after) == cl.Sub {
		return
	}

	b, err := json.Marshal(oidcSeat{Issuer: after.Issuer, Subject: after.Subject, Directory: env.Directory, Tenant: env.Tenant, Acting: cl.Tenant, Username: cl.Sub})
	if err != nil {
		return
	}

	_ = writeFileAtomic(seatPath(env), append(b, '\n'))
}

// signInBefore is the store as read before an exchange (zero for a keypair
// profile), for recordSeat.
func signInBefore(env Env) oidcauth.Status {
	if !UsesOIDC(env) {
		return oidcauth.Status{}
	}

	st, _ := oidcStatus(env)
	return st
}

// LearnSeat exchanges env's sign-in at the directory once and records the
// username it acts as. `parley login` calls it right after the sign-in.
func LearnSeat(ctx context.Context, env Env) (Claims, error) {
	return claimsOf(ctx, env)
}

// seatLearnTimeout bounds the one exchange a store makes to learn a seat
// that `parley login` could not.
const seatLearnTimeout = 15 * time.Second

// ensureSeat is the sign-in a store for env acts as, with its username
// known. A seat `parley login` could not learn (the directory was down, or
// refused) is learned here, once; a store is never built for a sign-in
// whose name it does not know, or its posts would carry no identity and
// nothing addressed to it would match.
func ensureSeat(env Env) (oidcauth.Status, error) {
	st, err := oidcStatus(env)
	if err != nil || seatUsername(env, st) != "" {
		return st, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), seatLearnTimeout)
	defer cancel()
	if _, err := claimsOf(ctx, env); err != nil {
		return st, fmt.Errorf("profile %s: the directory has not named this sign-in yet (%w); run the command again, or `%s`", env.Profile.Name, err, LoginHint(env))
	}

	now, err := oidcStatus(env)
	if err != nil {
		return st, err
	}

	if seatUsername(env, now) == "" {
		return st, fmt.Errorf("%w while it was being learned; run the command again", ErrSignInChanged)
	}

	return now, nil
}

// guardSignIn holds st's statefs client to the sign-in it was built for.
// Every request first reads the profile's token store (a few hundred
// bytes, no network): a sign-out stops it with a lost sign-in, and a
// sign-in as someone else with ErrSignInChanged, so a running wait
// notices `parley logout` or a re-login at its next request, not at its
// acting token's expiry. Every fresh acting token refreshes the recorded
// username, so a directory rename is picked up by the next exchange.
func guardSignIn(env Env, c *sfs.Client, base oidcauth.Status) {
	hc := c.HTTP
	if hc == nil {
		return
	}

	next := hc.Transport
	if next == nil {
		next = http.DefaultTransport
	}

	guarded := *hc
	guarded.Transport = &signInGuard{next: next, env: env, base: base}
	c.HTTP = &guarded
}

type signInGuard struct {
	next http.RoundTripper
	env  Env
	base oidcauth.Status
}

func (g *signInGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	st, err := oidcStatus(g.env)
	if err != nil {
		return nil, err
	}

	if !st.SignedIn {
		return nil, fmt.Errorf("%w: profile %s was signed out while this ran (`parley logout`, or the provider refused the sign-in)", oidcauth.ErrSignInRequired, g.env.Profile.Name)
	}

	if !sameSignIn(g.base, st) {
		return nil, fmt.Errorf("%w: profile %s is now signed in as subject %s, not %s", ErrSignInChanged, g.env.Profile.Name, st.Subject, g.base.Subject)
	}

	resp, err := g.next.RoundTrip(req)
	if err != nil || req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/auth/token") || resp.StatusCode != http.StatusOK {
		return resp, err
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return nil, err
	}

	resp.Body = io.NopCloser(bytes.NewReader(body))
	if cl, ok := actingClaims(body); ok {
		recordSeat(g.env, st, cl)
	}

	return resp, nil
}

// actingClaims reads the claims of the acting token in an /auth/token
// answer, without verifying it (it is the directory's own, used only to
// name the seat).
func actingClaims(body []byte) (Claims, bool) {
	var out struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(body, &out) != nil {
		return Claims{}, false
	}

	cl, err := decodeClaims(out.Token)
	return cl, err == nil
}

// ForgetSignIn drops what this profile derived from a sign-in: the seat
// record and the route/ticket cache. A ticket is a MAC key bound to the
// identity that minted it; the next sign-in may be someone else.
func ForgetSignIn(env Env) error {
	if !UsesOIDC(env) {
		return nil
	}

	if err := os.Remove(seatPath(env)); err != nil && !os.IsNotExist(err) {
		return err
	}

	others, _ := filepath.Glob(filepath.Join(env.DataDir, "oidc-seat-*.json"))
	for _, f := range others {
		_ = os.Remove(f)
	}

	return os.RemoveAll(filepath.Join(env.DataDir, "cache"))
}

// cacheScope is what keys this machine's route and ticket cache: the
// identity file for a keypair profile, the sign-in (issuer and subject)
// for an oidc one, "" when there is none to key it by.
func cacheScope(env Env) string {
	if !UsesOIDC(env) {
		return env.IdentityPath
	}

	st, err := oidcStatus(env)
	if err != nil || !st.SignedIn {
		return ""
	}

	return "oidc\x00" + st.Issuer + "\x00" + st.Subject
}

// writeFileAtomic writes b to path, 0600, through a temp file and a rename.
func writeFileAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}

	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}
