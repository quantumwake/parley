package plugin

// slackgateway.go pins the Slack gateway member of this organization, and
// builds the judge that formatPost and `parley read` ask.
//
// Which member is the gateway: "slack-gateway-<org>" or
// "<org>.slack-gateway-<org>". The one that is a live member of kind
// "service" is the gateway. If both are, parley trusts neither.
//
// A hook never asks the directory. The commands `parley join` and `parley
// arm` look up the member list one time (PinGateway) and write the name to
// a file in the profile's data directory, with the organization and the
// directory. Hooks only read that file. With no file, a post that says it
// comes from Slack gets the "not checked" mark: never verified, and never
// not verified.
//
// If the directory later names another member, parley keeps the old pin
// and records the new name as proposed. Only a person, in a terminal, can
// make it the pin (`parley gateway confirm`): an agent session is refused,
// as it is for `parley delegate allow`.
//
// The member list holds e-mail addresses. They are never decoded, logged
// or stored: only a name, a kind and whether the seat is retired are read.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/event"
)

// gatewayAsk bounds the one trip to the directory that a command makes.
const gatewayAsk = 10 * time.Second

// judgeNow is the clock that a post's age is judged against. Tests set it.
var judgeNow = time.Now

// DirMember is what parley reads of one member of the directory: its name,
// its kind, and whether its seat is retired. Never an e-mail address.
type DirMember struct {
	Username string
	Kind     string
	Retired  bool
}

// MemberDirectory is the port to the organization's member list.
type MemberDirectory interface {
	// Tenant is the slug of the organization that the seat acts in.
	Tenant(ctx context.Context) (string, error)
	// Members is every member of that organization, retired ones included.
	Members(ctx context.Context) ([]DirMember, error)
}

// FakeMemberDirectory is a MemberDirectory held in memory, for tests.
type FakeMemberDirectory struct {
	mu   sync.Mutex
	Slug string
	List []DirMember
	Err  error // every call fails with it when set
	Asks int   // how many times Members was called
}

// Tenant answers the slug.
func (f *FakeMemberDirectory) Tenant(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return "", f.Err
	}

	return f.Slug, nil
}

// Members answers the list.
func (f *FakeMemberDirectory) Members(context.Context) ([]DirMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Asks++
	if f.Err != nil {
		return nil, f.Err
	}

	return append([]DirMember(nil), f.List...), nil
}

// asked answers how many times the list was fetched.
func (f *FakeMemberDirectory) asked() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Asks
}

// liveMemberDirectory reads GET /api/v1/tenant/members with the acting
// token of env, as the other directory calls of parley do.
type liveMemberDirectory struct{ env Env }

// Tenant is env's tenant when it names one, else the acting token's.
func (d liveMemberDirectory) Tenant(ctx context.Context) (string, error) {
	if t := strings.TrimSpace(d.env.Tenant); t != "" {
		return t, nil
	}

	cl, err := claimsOf(ctx, d.env)
	if err != nil {
		return "", err
	}

	if cl.Tenant == "" {
		return "", errors.New("the acting token names no tenant")
	}

	return cl.Tenant, nil
}

// Members lists the members, keeping only name, kind and retirement.
func (d liveMemberDirectory) Members(ctx context.Context) ([]DirMember, error) {
	tok, err := actingToken(ctx, d.env)
	if err != nil {
		return nil, err
	}

	// The shape names only the fields parley reads. The e-mail address of
	// a member is in the body and is never decoded.
	var out struct {
		Members []struct {
			Username  string  `json:"username"`
			Kind      string  `json:"kind"`
			RetiredAt *string `json:"retired_at"`
		} `json:"members"`
	}
	if err := directoryCall(ctx, d.env, http.MethodGet, "/api/v1/tenant/members", tok, nil, &out); err != nil {
		return nil, err
	}

	list := make([]DirMember, 0, len(out.Members))
	for _, m := range out.Members {
		list = append(list, DirMember{Username: m.Username, Kind: m.Kind, Retired: m.RetiredAt != nil && *m.RetiredAt != ""})
	}

	return list, nil
}

// gatewayOf picks the gateway out of a member list for an organization:
// the candidate name that is a live service. Retired seats are skipped. It
// answers the name, and ambiguous when both names are live services.
func gatewayOf(slug string, list []DirMember) (name string, ambiguous bool) {
	var found []string
	for _, candidate := range gatewayCandidates(slug) {
		for _, m := range list {
			if m.Username == candidate && m.Kind == "service" && !m.Retired {
				found = append(found, candidate)
				break
			}
		}
	}

	switch len(found) {
	case 1:
		return found[0], false
	case 0:
		return "", false
	}

	return "", true
}

// gatewayPin is one pinned gateway: the member of one organization of one
// directory.
type gatewayPin struct {
	Directory string `json:"directory"`
	Tenant    string `json:"tenant"`
	Name      string `json:"name"`
	Proposed  string `json:"proposed,omitempty"` // another name that the directory gave later; waits for a person
	PinnedMs  int64  `json:"pinned_ms"`
}

// gatewayPins is the file: one entry for each directory and organization
// that this profile's data directory has met.
type gatewayPins struct {
	Pins []gatewayPin `json:"pins"`
}

// gatewayPinPath is the file that holds the pins.
func gatewayPinPath(env Env) string {
	if env.DataDir == "" {
		return ""
	}

	return filepath.Join(env.DataDir, "slack-gateway.json")
}

func readGatewayPins(path string) gatewayPins {
	var f gatewayPins
	if path == "" {
		return f
	}

	b, err := os.ReadFile(path)
	if err != nil {
		return f
	}

	if json.Unmarshal(b, &f) != nil {
		return gatewayPins{}
	}

	return f
}

func writeGatewayPins(path string, f gatewayPins) error {
	if path == "" {
		return errors.New("no data directory to keep the Slack gateway pin in")
	}

	b, err := json.Marshal(f)
	if err != nil {
		return err
	}

	return writeFileAtomic(path, append(b, '\n'))
}

// find is the entry for env's directory and tenant. With no tenant named,
// it is the one entry for the directory; with several, none.
func (f gatewayPins) find(env Env) (int, bool) {
	at, n := -1, 0
	for i, p := range f.Pins {
		if !SameDirectory(p.Directory, env.Directory) {
			continue
		}

		if t := strings.TrimSpace(env.Tenant); t != "" && t != p.Tenant {
			continue
		}

		at, n = i, n+1
	}

	return at, n == 1
}

// pinnedGateway is what a hook knows of the gateway: it reads the file,
// and asks nobody.
func pinnedGateway(env Env) (slug string, gw Gateway) {
	f := readGatewayPins(gatewayPinPath(env))
	i, ok := f.find(env)
	if !ok {
		return "", Gateway{}
	}

	p := f.Pins[i]
	if !isGatewayCandidate(p.Tenant, p.Name) {
		return "", Gateway{}
	}

	return p.Tenant, Gateway{Name: p.Name, Changed: p.Proposed != "" && p.Proposed != p.Name}
}

// PinResult says what PinGateway did.
type PinResult string

const (
	PinNone      PinResult = "no gateway member found"
	PinSet       PinResult = "pinned"
	PinKept      PinResult = "unchanged"
	PinChanged   PinResult = "the directory names another gateway; run parley gateway confirm in a terminal to accept it"
	PinAmbiguous PinResult = "two members have the gateway's name; nothing is pinned"
	PinFailed    PinResult = "the directory did not answer"
)

// PinGateway looks up the member list one time and pins the gateway. It is
// for commands (`parley join`, `parley arm`), never for a hook. It writes
// nothing when nothing changes, and never changes a pin that exists: a
// different name only becomes "proposed".
func PinGateway(ctx context.Context, env Env, dir MemberDirectory) (PinResult, string, error) {
	if dir == nil {
		dir = liveMemberDirectory{env}
	}

	ctx, cancel := context.WithTimeout(ctx, gatewayAsk)
	defer cancel()
	slug, err := dir.Tenant(ctx)
	if err != nil {
		return PinFailed, "", err
	}

	if slug == "" {
		return PinFailed, "", errors.New("no tenant")
	}

	list, err := dir.Members(ctx)
	if err != nil {
		return PinFailed, "", err
	}

	name, ambiguous := gatewayOf(slug, list)
	path := gatewayPinPath(env)
	f := readGatewayPins(path)
	at := -1
	for i, p := range f.Pins {
		if SameDirectory(p.Directory, env.Directory) && p.Tenant == slug {
			at = i
		}
	}

	switch {
	case ambiguous && at < 0:
		return PinAmbiguous, "", nil
	case ambiguous, name == "":
		return PinNone, "", nil
	case at < 0:
		f.Pins = append(f.Pins, gatewayPin{Directory: env.Directory, Tenant: slug, Name: name, PinnedMs: judgeNow().UnixMilli()})
		return PinSet, name, writeGatewayPins(path, f)
	case f.Pins[at].Name == name && f.Pins[at].Proposed == "":
		return PinKept, name, nil
	case f.Pins[at].Name == name:
		f.Pins[at].Proposed = ""
		return PinKept, name, writeGatewayPins(path, f)
	case f.Pins[at].Proposed == name:
		return PinChanged, name, nil
	}

	f.Pins[at].Proposed = name
	return PinChanged, name, writeGatewayPins(path, f)
}

// ErrNotInTerminal is the refusal of `parley gateway confirm` in an agent
// session.
var ErrNotInTerminal = errors.New("a person must confirm this in a terminal")

// ConfirmGateway makes the proposed gateway name the pin. It refuses in an
// agent session, as `parley delegate allow` does: an agent must not be able
// to change who the gateway is.
func ConfirmGateway(env Env) (string, error) {
	if host := agentHost(); host != "" {
		return "", fmt.Errorf("%w: this is an agent session (%s). The person runs parley gateway confirm in their own terminal", ErrNotInTerminal, host)
	}

	path := gatewayPinPath(env)
	f := readGatewayPins(path)
	i, ok := f.find(env)
	if !ok || f.Pins[i].Proposed == "" {
		return "", errors.New("no change waits for a confirmation")
	}

	p := &f.Pins[i]
	if !isGatewayCandidate(p.Tenant, p.Proposed) {
		return "", errors.New("the proposed name is not a gateway name of this organization")
	}

	p.Name, p.Proposed, p.PinnedMs = p.Proposed, "", judgeNow().UnixMilli()
	return p.Name, writeGatewayPins(path, f)
}

// GatewayStatus says, in one line, what is pinned for env.
func GatewayStatus(env Env) string {
	f := readGatewayPins(gatewayPinPath(env))
	i, ok := f.find(env)
	if !ok {
		return "no Slack gateway is pinned (parley join or parley arm pins it when the directory lists one)"
	}

	p := f.Pins[i]
	s := fmt.Sprintf("Slack gateway of %s: %s", p.Tenant, p.Name)
	if p.Proposed != "" && p.Proposed != p.Name {
		s += fmt.Sprintf("; the directory names %s now: run parley gateway confirm in a terminal to accept it", p.Proposed)
	}

	return s
}

// postJudge judges the posts of one delivery. It reads the pin file at
// most once, and only when a post speaks of Slack. It asks nobody.
type postJudge struct {
	env Env
	now func() time.Time

	once sync.Once
	slug string
	gw   Gateway
}

// newPostJudge is the judge of env.
func newPostJudge(env Env) *postJudge {
	return &postJudge{env: env, now: judgeNow}
}

// judge answers the verdict of one post. A nil judge says nothing.
func (j *postJudge) judge(e event.Event) SlackVerdict {
	if j == nil || !claimsSlack(e) {
		return SlackVerdict{}
	}

	j.once.Do(func() { j.slug, j.gw = pinnedGateway(j.env) })
	return JudgeSlackPost(e, j.slug, j.gw, j.now())
}
