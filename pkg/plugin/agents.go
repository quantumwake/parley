package plugin

// agents.go is what a signed-in person can do with the agents of their
// organization: invite one, add a key to one, list them, and end one. The directory decides
// who may (statefs cluster/pkg/api/sponsors.go and invitations.go); these
// calls use the person's acting token.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/profile"
)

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

// AgentInvitation is one minted invitation. Token is the secret: whoever
// holds it can enroll.
type AgentInvitation struct {
	ID     string            `json:"id"`
	Labels map[string]string `json:"labels"`
	Token  string            `json:"-"`
}

// InviteAgent is POST /api/v1/tenant/invitations in the profile's
// organization, as the signed-in person: one use, for one agent seat that
// the directory ties to them (it is the sponsor, so none is named). The
// directory keeps labels with the invitation and copies them to the agent.
// With idle, the directory ends the seat when it got no token for that long;
// 0 keeps it.
func InviteAgent(ctx context.Context, env Env, name string, caps []string, labels map[string]string, idle time.Duration) (AgentInvitation, error) {
	body := map[string]any{"kind": "agent", "name_prefix": name, "caps": caps, "uses": 1,
		"ttl_seconds": int(agentInvitationTTL.Seconds()), "labels": labels}
	if idle > 0 {
		body["ephemeral_seconds"] = int(idle.Seconds())
	}

	var out struct {
		Invitation AgentInvitation `json:"invitation"`
		Token      string          `json:"token"`
	}
	if err := actingCall(ctx, env, http.MethodPost, "/api/v1/tenant/invitations", body, &out); err != nil {
		return AgentInvitation{}, err
	}

	// The token goes to the enrollment's parser, so it must be what it
	// should be: not a flag, and not a URL of another directory.
	if !strings.HasPrefix(out.Token, "in_") {
		return AgentInvitation{}, errors.New("the directory answered without an invitation")
	}

	inv := out.Invitation
	inv.Token = out.Token
	return inv, nil
}

// RevokeAgentInvitation ends an invitation that was not used.
func RevokeAgentInvitation(ctx context.Context, env Env, id string) error {
	return actingCall(ctx, env, http.MethodDelete, "/api/v1/tenant/invitations/"+url.PathEscape(id), nil, nil)
}

// AgentKeyToken is POST /api/v1/tenant/enroll-tokens as the signed-in person:
// one use, for one more key on an agent that is there. The directory takes it
// only for an agent that is tied to them, or one that has no key yet. The
// token is a secret.
func AgentKeyToken(ctx context.Context, env Env, username string, caps []string) (string, error) {
	var out struct {
		Token    string `json:"token"`
		Username string `json:"username"`
	}
	body := map[string]any{"username": username, "caps": caps}
	if err := actingCall(ctx, env, http.MethodPost, "/api/v1/tenant/enroll-tokens", body, &out); err != nil {
		return "", err
	}

	if !strings.HasPrefix(out.Token, "en_") || out.Username != username {
		return "", errors.New("the directory answered without an enrollment token for " + username)
	}

	return out.Token, nil
}

// EndAgentKeyToken ends an enrollment token that was not used.
func EndAgentKeyToken(ctx context.Context, env Env, token string) error {
	return actingCall(ctx, env, http.MethodPost, "/api/v1/tenant/enroll-tokens/revoke", map[string]any{"token": token}, nil)
}

// AgentKey is one key of an agent.
type AgentKey struct {
	ID          string   `json:"id"`
	Caps        []string `json:"caps"`
	Fingerprint string   `json:"fingerprint"` // of a public key; see KeyFingerprint
}

// KeyFingerprint is the directory's short name for a public key: the first 8
// hex of SHA-256 over the raw key. "" for a key that cannot be read.
func KeyFingerprint(publicKey string) string {
	raw, err := base64.StdEncoding.DecodeString(publicKey)
	if err != nil || len(raw) == 0 {
		return ""
	}

	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:4])
}

// EndAgentKey revokes one key of an agent.
func EndAgentKey(ctx context.Context, env Env, username, id string) error {
	return actingCall(ctx, env, http.MethodDelete, "/api/v1/tenant/authenticators/"+url.PathEscape(id)+"?username="+url.QueryEscape(username), nil, nil)
}

// AgentKeys is every key that an agent can sign in with.
func AgentKeys(ctx context.Context, env Env, username string) ([]AgentKey, error) {
	var keys struct {
		Authenticators []AgentKey `json:"authenticators"`
	}
	err := actingCall(ctx, env, http.MethodGet, "/api/v1/tenant/authenticators?username="+url.QueryEscape(username), nil, &keys)
	return keys.Authenticators, err
}

// AgentSeat is one agent of the organization.
type AgentSeat struct {
	Username  string            `json:"username"`
	Kind      string            `json:"kind"`
	Sponsor   string            `json:"sponsor"`    // the member it is tied to; "" for none
	InvitedBy string            `json:"invited_by"` // the invitation's id
	CreatedAt time.Time         `json:"created_at"`
	RetiredAt *time.Time        `json:"retired_at"`
	Labels    map[string]string `json:"-"` // its invitation's, when the directory still lists it
}

// Agents is every live agent seat of the organization, by name.
func Agents(ctx context.Context, env Env) ([]AgentSeat, error) {
	var members struct {
		Members []AgentSeat `json:"members"`
	}
	if err := actingCall(ctx, env, http.MethodGet, "/api/v1/tenant/members", nil, &members); err != nil {
		return nil, err
	}

	// The labels are a help, not the answer: a member who is not an admin
	// cannot read them.
	var invited struct {
		Invitations []AgentInvitation `json:"invitations"`
	}
	_ = actingCall(ctx, env, http.MethodGet, "/api/v1/tenant/invitations", nil, &invited)
	labels := map[string]map[string]string{}
	for _, inv := range invited.Invitations {
		labels[inv.ID] = inv.Labels
	}

	var out []AgentSeat
	for _, m := range members.Members {
		if m.RetiredAt != nil || !isAgentKind(m.Kind) {
			continue
		}

		m.Labels = labels[m.InvitedBy]
		out = append(out, m)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

// Ended is what is left of an agent.
type Ended struct {
	SeatStays  bool // only its keys are revoked
	Namespaces int  // what it owned, when the directory says so. They stay
}

// EndAgent removes an agent's seat. The directory removes one that owns
// channels when a live sponsor can take them over. In all other cases, and
// before statefs v0.8.0, it keeps the seat, so that nobody loses the channels;
// its keys are revoked then, which ends its sign-in all the same.
func EndAgent(ctx context.Context, env Env, username string) (Ended, error) {
	var gone struct {
		Namespaces int `json:"namespaces"`
	}
	err := actingCall(ctx, env, http.MethodDelete, "/api/v1/tenant/members/"+url.PathEscape(username), nil, &gone)
	if DirectoryCode(err) != "seat_owns_namespaces" {
		return Ended{Namespaces: gone.Namespaces}, err
	}

	keys, err := AgentKeys(ctx, env, username)
	if err != nil {
		return Ended{SeatStays: true}, err
	}

	for _, k := range keys {
		if err := EndAgentKey(ctx, env, username, k.ID); err != nil {
			return Ended{SeatStays: true}, err
		}
	}

	return Ended{SeatStays: true}, nil
}

// SponsorAway is true when the directory stopped an agent because the person
// who made it has not signed in for some time, or is gone.
func SponsorAway(err error) bool {
	return err != nil && (DirectoryCode(err) == "sponsor_inactive" || strings.Contains(err.Error(), `"sponsor_inactive"`))
}

// OldDirectoryAddress says err is a sign-in or an enrollment that the
// directory answered with a redirect. The statefs client does not follow one:
// the request holds the proof of who asks, and it is for the address that
// parley has.
func OldDirectoryAddress(err error) bool {
	return err != nil && strings.Contains(err.Error(), "a redirect to ") && strings.Contains(err.Error(), "which this client does not follow")
}

// actingCall is directoryCall with env's acting token.
func actingCall(ctx context.Context, env Env, method, path string, body, out any) error {
	tok, err := actingToken(ctx, env)
	if err != nil {
		return err
	}

	return directoryCall(ctx, env, method, path, tok, body, out)
}
