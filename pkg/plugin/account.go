package plugin

// account.go is the accounts model (statefs RFC-0031) as an oidc profile
// sees it: a sign-in is an ACCOUNT, and an account acts only inside an
// organization (a tenant) it holds a seat in.
//
// In plain words: `parley login` signs a person in at the identity
// provider, then asks the directory for their account
// (POST /api/v1/account, which creates it on first use). The account
// lists its organizations. With one, parley uses it; with several, the
// person picks one (`--org`, or a prompt) and the profile remembers it in
// its tenant field; with none, the person creates one
// (`parley org create`) or redeems an invitation (`parley org join`).
//
// Every account route takes the provider's id_token as the bearer, never
// an acting token, and none mints a credential: an account with no seat
// reaches no data. The tenant the profile names is what every later token
// exchange asks for (Credentials), exactly as before.
//
// A directory without accounts (an older statefs, accounts off, or an
// issuer that seats people by scope only) answers ErrNoAccounts or
// signup_closed; login then exchanges the id_token as it always did, so
// the scope-seated model keeps working unchanged. A signup_closed that
// names "signup": "invite" is different: the only way in is redeeming an
// invitation, so login says so and does not exchange.
//
// Keypair profiles never reach this file: their tenant is set with
// --tenant, and their seats come from enrollment.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	sfs "github.com/quantumwake/statefs/client"

	"github.com/quantumwake/parley/pkg/profile"
)

// ErrNoAccounts is a directory that does not serve the account routes:
// one older than RFC-0031, or one with accounts turned off.
var ErrNoAccounts = errors.New("this directory has no accounts")

// DirectoryError is a refusal from an account or tenant route, with the
// directory's machine code ("no_seat", "slug_taken", ...). Signup is the
// sign-up policy a signup_closed refusal names ("invite" or "closed"; ""
// from a directory older than invitation-only sign-up).
type DirectoryError struct {
	Status  int
	Code    string
	Message string
	Signup  string
}

func (e *DirectoryError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("directory answered HTTP %d: %s", e.Status, e.Message)
	}

	return fmt.Sprintf("directory answered HTTP %d %s: %s", e.Status, e.Code, e.Message)
}

// DirectoryCode is err's directory code, "" when err is not a refusal.
func DirectoryCode(err error) string {
	var de *DirectoryError
	if errors.As(err, &de) {
		return de.Code
	}

	return ""
}

// DirectorySignup is the sign-up policy err's refusal names, "" when err
// is not a refusal or names none.
func DirectorySignup(err error) string {
	var de *DirectoryError
	if errors.As(err, &de) {
		return de.Signup
	}

	return ""
}

// Org is one organization (tenant) an account can act in.
type Org struct {
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	IsAdmin     bool   `json:"is_admin"`
	CreatedByMe bool   `json:"created_by_me"`
	// Mapped is a seat the identity provider's claims give (the
	// scope-seated model), not one the account holds itself.
	Mapped bool `json:"-"`
}

// Account is the directory's view of the signed-in person
// (GET/POST /api/v1/account).
type Account struct {
	Issuer        string   `json:"issuer"`
	Email         string   `json:"email"`
	Signup        string   `json:"signup"`
	Exists        bool     `json:"exists"`
	Username      string   `json:"username"`
	Tenants       []Org    `json:"tenants"`
	MappedTenants []string `json:"mapped_tenants"`
	CanCreate     bool     `json:"can_create"`
	Quota         struct {
		Used  int `json:"used"`
		Limit int `json:"limit"`
	} `json:"quota"`
}

// Orgs is every organization the account may act in: its own seats, then
// the provider-mapped ones it does not already hold, sorted by slug.
func (a Account) Orgs() []Org {
	out := append([]Org{}, a.Tenants...)
	for _, slug := range a.MappedTenants {
		if slices.ContainsFunc(out, func(o Org) bool { return o.Slug == slug }) {
			continue
		}

		out = append(out, Org{Slug: slug, Mapped: true})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out
}

// Slugs is the slugs of orgs, in order.
func Slugs(orgs []Org) []string {
	out := make([]string, 0, len(orgs))
	for _, o := range orgs {
		out = append(out, o.Slug)
	}

	return out
}

// Pick is what PickOrg decided.
type Pick int

const (
	// PickNone: the account holds no organization yet.
	PickNone Pick = iota
	// PickOne: the slug PickOrg answered.
	PickOne
	// PickAsk: several organizations and nothing chose one.
	PickAsk
)

// PickOrg chooses among slugs: the one asked for (it must be one of them),
// else the profile's current tenant when it is one of them, else the only
// one. Several and none chosen is PickAsk; none at all is PickNone.
func PickOrg(slugs []string, asked, current string) (string, Pick, error) {
	if asked != "" && !slices.Contains(slugs, asked) {
		return "", PickNone, fmt.Errorf("this account holds no seat in organization %q (%s)", asked, orgsPhrase(slugs))
	}

	if asked != "" {
		return asked, PickOne, nil
	}

	if len(slugs) == 0 {
		return "", PickNone, nil
	}

	if current != "" && slices.Contains(slugs, current) {
		return current, PickOne, nil
	}

	if len(slugs) == 1 {
		return slugs[0], PickOne, nil
	}

	return "", PickAsk, nil
}

func orgsPhrase(slugs []string) string {
	if len(slugs) == 0 {
		return "it holds none"
	}

	return "its organizations: " + strings.Join(slugs, ", ")
}

// accountBodyCap bounds what an account route may answer.
const accountBodyCap = 1 << 20

// accountCall sends one account route with env's current id_token as the
// bearer and decodes the answer into out (nil: ignore it).
func accountCall(ctx context.Context, env Env, method, path string, body, out any) error {
	if err := RequireSignIn(env); err != nil {
		return err
	}

	c, err := OIDCClient(env)
	if err != nil {
		return err
	}

	token, err := c.IDToken(ctx)
	if err != nil {
		return err
	}

	return directoryCall(ctx, env, method, path, token, body, out)
}

// directoryCall sends one JSON request to env's directory with bearer.
// A route the directory does not serve is ErrNoAccounts; any other
// refusal is a *DirectoryError.
func directoryCall(ctx context.Context, env Env, method, path, bearer string, body, out any) error {
	if env.Directory == "" {
		return errors.New("this profile names no directory")
	}

	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}

		rd = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, env.Directory+path, rd)
	if err != nil {
		return err
	}

	req.Header.Set("Authorization", "Bearer "+bearer)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := env.HTTPClient(30 * time.Second).Do(req)
	if err != nil {
		return err
	}

	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, accountBodyCap))
	if err != nil {
		return err
	}

	if resp.StatusCode >= 300 {
		return refusal(resp.StatusCode, raw)
	}

	if out == nil || len(raw) == 0 {
		return nil
	}

	return json.Unmarshal(raw, out)
}

// refusal reads a directory refusal. A 404 or 405 with no code is a route
// the directory does not have; 503 accounts_disabled is accounts off.
func refusal(status int, raw []byte) error {
	var e struct {
		Error  string `json:"error"`
		Code   string `json:"code"`
		Signup string `json:"signup"`
	}
	_ = json.Unmarshal(raw, &e)

	noRoute := (status == http.StatusNotFound || status == http.StatusMethodNotAllowed) && e.Code == ""
	if noRoute || e.Code == "accounts_disabled" {
		return ErrNoAccounts
	}

	msg := e.Error
	if msg == "" {
		msg = strings.TrimSpace(string(raw))
		if len(msg) > 200 {
			msg = msg[:200]
		}
	}

	return &DirectoryError{Status: status, Code: e.Code, Message: msg, Signup: e.Signup}
}

// EnsureAccount is POST /api/v1/account: the signed-in person's account,
// created on first use where sign-up is open.
func EnsureAccount(ctx context.Context, env Env) (Account, error) {
	var a Account
	err := accountCall(ctx, env, http.MethodPost, "/api/v1/account", nil, &a)
	return a, err
}

// ReadAccount is GET /api/v1/account: the account as it is, never created.
func ReadAccount(ctx context.Context, env Env) (Account, error) {
	var a Account
	err := accountCall(ctx, env, http.MethodGet, "/api/v1/account", nil, &a)
	return a, err
}

// CreateOrg is POST /api/v1/account/tenants: a new organization with the
// account as its admin. slug "" lets the directory make one from the name.
func CreateOrg(ctx context.Context, env Env, displayName, slug string) (Org, error) {
	body := map[string]string{"display_name": displayName}
	if slug != "" {
		body["slug"] = slug
	}

	var out struct {
		Tenant Org `json:"tenant"`
	}
	err := accountCall(ctx, env, http.MethodPost, "/api/v1/account/tenants", body, &out)
	return out.Tenant, err
}

// RedeemInvitation is POST /api/v1/account/invitations/redeem: a seat in
// the invitation's organization.
func RedeemInvitation(ctx context.Context, env Env, code string) (Org, error) {
	var out struct {
		Tenant Org `json:"tenant"`
	}
	err := accountCall(ctx, env, http.MethodPost, "/api/v1/account/invitations/redeem", map[string]string{"token": code}, &out)
	return out.Tenant, err
}

// PersonInvitation is one minted invitation; Code is the secret, shown once.
type PersonInvitation struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	IsAdmin   bool   `json:"is_admin"`
	UsesLeft  int    `json:"uses_left"`
	ExpiresAt string `json:"expires_at"`
	Code      string `json:"-"`
}

// InvitePerson is POST /api/v1/tenant/person-invitations in the profile's
// organization, as its admin seat (an acting token, not the id_token).
// email "" is anyone with the code; uses 0 is the directory's default (1).
func InvitePerson(ctx context.Context, env Env, email string, admin bool, uses int) (PersonInvitation, error) {
	tok, err := actingToken(ctx, env)
	if err != nil {
		return PersonInvitation{}, err
	}

	body := map[string]any{"admin": admin}
	if email != "" {
		body["email"] = email
	}

	if uses > 0 {
		body["uses"] = uses
	}

	var out struct {
		Invitation PersonInvitation `json:"invitation"`
		Token      string           `json:"token"`
	}
	if err := directoryCall(ctx, env, http.MethodPost, "/api/v1/tenant/person-invitations", tok, body, &out); err != nil {
		return PersonInvitation{}, err
	}

	inv := out.Invitation
	inv.Code = out.Token
	return inv, nil
}

// agentInvitationTTL is how long an agent's invitation lives. It is redeemed
// by the command that minted it, so a few minutes are plenty.
const agentInvitationTTL = 5 * time.Minute

// agentNameRe is what the directory takes as a name prefix.
var agentNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,31}$`)

// ValidAgentName says whether an agent, and the profile with its key, can
// have this name. The directory adds a part of the key to it.
func ValidAgentName(name string) error {
	if !agentNameRe.MatchString(name) {
		return errors.New("an agent's name has at most 32 characters: a-z, 0-9, and - _ . after the first one")
	}

	return profile.ValidName(name)
}

// InviteAgent is POST /api/v1/tenant/invitations in the profile's
// organization, as the signed-in person: one use, for one agent seat that
// the directory ties to them (it is the sponsor, so none is named). The
// answer is the secret token; whoever holds it can enroll.
func InviteAgent(ctx context.Context, env Env, name string, caps []string) (string, error) {
	tok, err := actingToken(ctx, env)
	if err != nil {
		return "", err
	}

	body := map[string]any{"kind": "agent", "name_prefix": name, "caps": caps, "uses": 1, "ttl_seconds": int(agentInvitationTTL.Seconds())}
	var out struct {
		Token string `json:"token"`
	}
	if err := directoryCall(ctx, env, http.MethodPost, "/api/v1/tenant/invitations", tok, body, &out); err != nil {
		return "", err
	}

	if out.Token == "" {
		return "", errors.New("the directory answered without an invitation")
	}

	return out.Token, nil
}

// SponsorAway is true when the directory stopped an agent because the person
// who made it has not signed in for some time, or is gone.
func SponsorAway(err error) bool {
	return err != nil && (DirectoryCode(err) == "sponsor_inactive" || strings.Contains(err.Error(), `"sponsor_inactive"`))
}

// actingToken exchanges env's credential for an acting token in its tenant.
func actingToken(ctx context.Context, env Env) (string, error) {
	if err := RequireSignIn(env); err != nil {
		return "", err
	}

	c := sfs.New(env.Directory, "", env.HTTPClient(30*time.Second))
	c.Credentials = Credentials(env)
	return c.ActingToken(ctx)
}

// UseOrg makes slug the tenant env's profile acts in, and drops what the
// profile derived from acting elsewhere (the seat record, the route and
// ticket cache). It answers the env as it now is. A keypair or legacy
// profile is refused: it acts in the tenant its enrollment named.
func UseOrg(env Env, slug string) (Env, error) {
	if !UsesOIDC(env) || !env.Profile.Named() {
		return env, fmt.Errorf("profile %s signs in with an enrolled key; organizations are for profiles that sign in with `parley login` (auth oidc); its tenant comes from its enrollment", env.Profile.Label())
	}

	if v := ProfileEnv(env.Profile, "STATEFS_TENANT"); v != "" && v != slug {
		return env, fmt.Errorf("STATEFS_TENANT=%s is set and this profile allows it to override; unset it to choose organization %s", v, slug)
	}

	f, _, err := profile.Load(env.Profile.Name)
	if err != nil {
		return env, err
	}

	if f.Tenant == slug {
		return reread(env), nil
	}

	f.Tenant = slug
	if err := profile.Save(f); err != nil {
		return env, err
	}

	next := reread(env)
	return next, ForgetSignIn(next)
}

// reread is env with its profile read again, keeping the parley binary
// the caller runs the id-token command with.
func reread(env Env) Env {
	next := EnvFromProcess()
	next.Self = env.Self
	return next
}

// NoSeat reports the directory's "signed in, but no seat yet" answer
// (403 no_seat), from an account route or flattened by the token exchange.
func NoSeat(err error) bool {
	return err != nil && (DirectoryCode(err) == "no_seat" || strings.Contains(err.Error(), `"code":"no_seat"`))
}

// inviteCodeShape is an invitation code: letters, digits, "_" and "-".
var inviteCodeShape = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ParseInvitation answers the code in a pasted invitation link or code,
// the way the console reads one: the part after '#' in a link, or the
// text itself. A link with no '#<code>' (cut off when copied) is refused.
func ParseInvitation(text string) (string, error) {
	t := strings.TrimSpace(text)
	code := t
	if i := strings.LastIndex(t, "#"); i >= 0 {
		code = strings.TrimSpace(t[i+1:])
	}

	isLink := strings.Contains(t, "://") || strings.Contains(t, "/")
	if isLink && !strings.Contains(t, "#") {
		return "", errors.New("that link holds no invitation code (it ends at #<code>; copy the whole link)")
	}

	if code == "" || !inviteCodeShape.MatchString(code) {
		return "", errors.New("not an invitation link or code")
	}

	return code, nil
}

// ConsoleURL is the console a person can use beside env's directory, by
// the statefs convention directory.<domain> → home.<domain>; "" when the
// directory does not follow it.
func ConsoleURL(env Env) string {
	u, err := url.Parse(env.Directory)
	if err != nil || u.Host == "" {
		return ""
	}

	rest, ok := strings.CutPrefix(u.Host, "directory.")
	if !ok {
		return ""
	}

	return u.Scheme + "://home." + rest
}

// JoinLink is the console link for an invitation code, "" without a console.
func JoinLink(env Env, code string) string {
	c := ConsoleURL(env)
	if c == "" {
		return ""
	}

	return c + "/join#" + code
}

// ChooseTenants is the tenants a "choose a tenant" exchange refusal lists
// (several seats and none named), nil for any other error.
func ChooseTenants(err error) []string {
	if err == nil {
		return nil
	}

	return chooseTenants(err)
}
