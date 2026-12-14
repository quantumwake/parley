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
	"io/fs"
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
	ID       string // the seat's own id, when the directory gives one
	Created  string // when the seat was made, when the directory says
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
			ID        string  `json:"id"`
			Username  string  `json:"username"`
			Kind      string  `json:"kind"`
			CreatedAt string  `json:"created_at"`
			RetiredAt *string `json:"retired_at"`
		} `json:"members"`
	}
	if err := directoryCall(ctx, d.env, http.MethodGet, "/api/v1/tenant/members", tok, nil, &out); err != nil {
		return nil, err
	}

	list := make([]DirMember, 0, len(out.Members))
	for _, m := range out.Members {
		list = append(list, DirMember{Username: m.Username, Kind: m.Kind, Retired: m.RetiredAt != nil && *m.RetiredAt != "", ID: m.ID, Created: m.CreatedAt})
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
// directory, as the seat of this machine saw it.
type gatewayPin struct {
	Directory string   `json:"directory"`
	Tenant    string   `json:"tenant"`
	Seat      string   `json:"seat,omitempty"`  // older files: the one seat that pinned it (seatKey)
	Seats     []string `json:"seats,omitempty"` // the seats of this machine that use this pin (seatKey)
	Name      string   `json:"name"`
	MemberID  string   `json:"member_id,omitempty"` // the member's own id, when the directory gave one
	Created   string   `json:"created,omitempty"`   // when the member was made, when the directory said

	// Proposed is what the directory names now, when it is not the pin: a
	// different name, or the same name on another member (one that was
	// removed and made again). It waits for a person (ConfirmGateway).
	Proposed        string `json:"proposed,omitempty"`
	ProposedID      string `json:"proposed_id,omitempty"`
	ProposedCreated string `json:"proposed_created,omitempty"`

	PinnedMs int64 `json:"pinned_ms"`
}

// gatewayPins is the file: one entry for each directory and organization
// that this profile's data directory has met.
type gatewayPins struct {
	Pins []gatewayPin `json:"pins"`

	// broken: the file exists and cannot be read or decoded. That is not "no
	// pin": a pending "member changed" may be lost with it.
	broken bool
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
	if errors.Is(err, fs.ErrNotExist) {
		return f
	}

	// A file that exists holds at least one pin. An empty file, null, {} and a
	// list with no pins are broken, not "no pin": a pending change may be
	// lost with them. A file with no pin is removed, never written empty.
	if err != nil || json.Unmarshal(b, &f) != nil || len(f.Pins) == 0 {
		return gatewayPins{broken: true}
	}

	return f
}

func writeGatewayPins(path string, f gatewayPins) error {
	if path == "" {
		return errors.New("no data directory to keep the Slack gateway pin in")
	}

	if len(f.Pins) == 0 {
		return os.Remove(path)
	}

	b, err := json.Marshal(f)
	if err != nil {
		return err
	}

	return writeFileAtomic(path, append(b, '\n'))
}

// withPinLock runs fn while it holds the lock of the pin file, so two
// commands that run together (two joins) do not write over each other.
// It waits up to three seconds for the lock.
func withPinLock(path string, fn func() error) error {
	if path == "" {
		return errors.New("no data directory to keep the Slack gateway pin in")
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	var lock *os.File
	var err error
	for i := 0; i < 60; i++ {
		if lock, err = tryLock(path + ".lock"); err == nil {
			break
		}

		time.Sleep(50 * time.Millisecond)
	}

	if err != nil {
		return fmt.Errorf("the Slack gateway pin is in use by another parley: %w", err)
	}

	defer lock.Close()
	return fn()
}

// seatKey names the seat of this machine that acts: the profile and the
// identity. A pin made by one seat is used by that seat, and by no other.
func seatKey(env Env) string {
	return env.Profile.Label() + "/" + IdentityName(env)
}

// pinGroup is every entry of the file for one directory and organization,
// as one pin. An older file has one entry for each seat; entries that name
// the same member are one pin. Entries that do not agree are a conflict.
type pinGroup struct {
	pin      gatewayPin
	conflict bool
}

// seatsOf are the seats that use a pin.
func (p gatewayPin) seatsOf() []string {
	seats := append([]string(nil), p.Seats...)
	if p.Seat != "" {
		seats = append(seats, p.Seat)
	}

	return seats
}

func (p gatewayPin) hasSeat(seat string) bool {
	for _, s := range p.seatsOf() {
		if s != "" && s == seat {
			return true
		}
	}

	return false
}

// agrees says whether two entries name the same member: the same name, and
// the same id and creation time where both have them.
func (p gatewayPin) agrees(o gatewayPin) bool {
	if p.Name != o.Name {
		return false
	}

	if p.MemberID != "" && o.MemberID != "" && p.MemberID != o.MemberID {
		return false
	}

	if p.Created != "" && o.Created != "" && p.Created != o.Created {
		return false
	}

	return p.Proposed == "" || o.Proposed == "" || (p.Proposed == o.Proposed && p.ProposedID == o.ProposedID && p.ProposedCreated == o.ProposedCreated)
}

// groups merges the entries of each directory and organization.
func (f gatewayPins) groups() []pinGroup {
	var out []pinGroup
	for _, p := range f.Pins {
		at := -1
		for i, g := range out {
			if SameDirectory(g.pin.Directory, p.Directory) && g.pin.Tenant == p.Tenant {
				at = i
			}
		}

		if at < 0 {
			p.Seats, p.Seat = p.seatsOf(), ""
			out = append(out, pinGroup{pin: p})
			continue
		}

		g := &out[at]
		if !g.pin.agrees(p) {
			g.conflict = true
		}

		g.pin.Seats = append(g.pin.Seats, p.seatsOf()...)
		if g.pin.MemberID == "" {
			g.pin.MemberID = p.MemberID
		}

		if g.pin.Created == "" {
			g.pin.Created = p.Created
		}

		if g.pin.Proposed == "" {
			g.pin.Proposed, g.pin.ProposedID, g.pin.ProposedCreated = p.Proposed, p.ProposedID, p.ProposedCreated
		}
	}

	return out
}

// pinState is how a pin lookup ended.
type pinState int

const (
	pinNone    pinState = iota // no pin for this seat
	pinFound                   // one pin
	pinTrouble                 // the file cannot be read, or its pins disagree: fail closed
)

// lookup is the pin of env. With a tenant named (STATEFS_TENANT, or the
// profile's), the pin of that organization. With none, the pin of the
// organization that this very seat pinned: no seat takes the pin of
// another organization, and a seat that pinned two has no one.
func (f gatewayPins) lookup(env Env) (pinGroup, pinState) {
	if f.broken {
		return pinGroup{}, pinTrouble
	}

	tenant := strings.TrimSpace(env.Tenant)
	var found []pinGroup
	for _, g := range f.groups() {
		if !SameDirectory(g.pin.Directory, env.Directory) {
			continue
		}

		if tenant != "" && tenant != g.pin.Tenant {
			continue
		}

		if tenant == "" && !g.pin.hasSeat(seatKey(env)) {
			continue
		}

		found = append(found, g)
	}

	switch {
	case len(found) == 0 || len(found) > 1:
		return pinGroup{}, pinNone
	case found[0].conflict:
		return found[0], pinTrouble
	}

	return found[0], pinFound
}

// put makes g the one entry of its directory and organization.
func (f *gatewayPins) put(g gatewayPin) {
	kept := f.Pins[:0:0]
	for _, p := range f.Pins {
		if !(SameDirectory(p.Directory, g.Directory) && p.Tenant == g.Tenant) {
			kept = append(kept, p)
		}
	}

	g.Seat = ""
	f.Pins = append(kept, g)
}

// pinnedGateway is what a hook knows of the gateway: it reads the file,
// and asks nobody. A file that cannot be trusted is "changed": the mark
// asks for `parley gateway confirm`, and nothing is verified.
func pinnedGateway(env Env) (slug string, gw Gateway) {
	g, state := readGatewayPins(gatewayPinPath(env)).lookup(env)
	switch state {
	case pinTrouble:
		return "", Gateway{Changed: true}
	case pinNone:
		return "", Gateway{}
	}

	p := g.pin
	if !isGatewayCandidate(p.Tenant, p.Name) {
		return "", Gateway{}
	}

	return p.Tenant, Gateway{Name: p.Name, Changed: p.Proposed != ""}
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
	PinTrouble   PinResult = "the pin file cannot be trusted (it cannot be read, or its pins disagree); run parley gateway confirm in a terminal to clear it"
)

// memberNamed is the live member with this name.
func memberNamed(list []DirMember, name string) DirMember {
	for _, m := range list {
		if m.Username == name && m.Kind == "service" && !m.Retired {
			return m
		}
	}

	return DirMember{}
}

// sameMember says whether the member of the directory is the pinned one:
// the same name, and the same id and creation time where both sides have
// them. A member removed and made again under the same name is not.
func (p gatewayPin) sameMember(m DirMember) bool {
	if p.Name != m.Username {
		return false
	}

	if p.MemberID != "" && m.ID != "" && p.MemberID != m.ID {
		return false
	}

	return p.Created == "" || m.Created == "" || p.Created == m.Created
}

// PinGateway looks up the member list one time and pins the gateway. It is
// for commands (`parley join`, `parley arm`), never for a hook. It writes
// nothing when nothing changes, and never changes a pin that exists: a
// different member only becomes "proposed". The file is locked while it is
// changed.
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
	m := memberNamed(list, name)
	path := gatewayPinPath(env)
	res := PinNone
	err = withPinLock(path, func() error {
		f := readGatewayPins(path)
		if f.broken {
			res = PinTrouble
			return nil
		}

		var group pinGroup
		at := -1
		for _, g := range f.groups() {
			if SameDirectory(g.pin.Directory, env.Directory) && g.pin.Tenant == slug {
				group, at = g, 0
			}
		}

		switch {
		case at >= 0 && group.conflict:
			res = PinTrouble
			return nil
		case ambiguous && at < 0:
			res = PinAmbiguous
			return nil
		case ambiguous, name == "":
			res = PinNone
			return nil
		case at < 0:
			f.put(gatewayPin{Directory: env.Directory, Tenant: slug, Seats: []string{seatKey(env)}, Name: name, MemberID: m.ID, Created: m.Created, PinnedMs: judgeNow().UnixMilli()})
			res = PinSet
			return writeGatewayPins(path, f)
		}

		p := group.pin
		known := p.hasSeat(seatKey(env))
		if !known {
			p.Seats = append(p.Seats, seatKey(env))
		}

		switch {
		case p.sameMember(m) && p.Proposed == "":
			res = PinKept
			if known && len(f.Pins) == len(f.groups()) {
				return nil
			}
		case p.sameMember(m):
			p.Proposed, p.ProposedID, p.ProposedCreated = "", "", ""
			res = PinKept
		case p.Proposed == name && p.ProposedID == m.ID && p.ProposedCreated == m.Created && known:
			res = PinChanged
			return nil
		default:
			p.Proposed, p.ProposedID, p.ProposedCreated = name, m.ID, m.Created
			res = PinChanged
		}

		f.put(p)
		return writeGatewayPins(path, f)
	})
	if err != nil {
		return PinFailed, "", err
	}

	return res, name, nil
}

// ErrNotInTerminal is the refusal of `parley gateway confirm` in an agent
// session.
var ErrNotInTerminal = errors.New("a person must confirm this in a terminal")

// ConfirmGateway makes the proposed gateway the pin. It refuses in an
// agent session, as `parley delegate allow` does: an agent must not be able
// to change who the gateway is.
func ConfirmGateway(env Env) (string, error) {
	if host := agentHost(); host != "" {
		return "", fmt.Errorf("%w: this is an agent session (%s). The person runs parley gateway confirm in their own terminal", ErrNotInTerminal, host)
	}

	path := gatewayPinPath(env)
	var name string
	err := withPinLock(path, func() error {
		f := readGatewayPins(path)
		g, state := f.lookup(env)
		switch {
		case f.broken:
			// A person clears a file that cannot be read. The next join pins
			// what the directory names.
			return os.Remove(path)
		case state == pinTrouble:
			f.dropGroup(g.pin)
			return writeGatewayPins(path, f)
		case state != pinFound || g.pin.Proposed == "":
			return errors.New("no change waits for a confirmation")
		}

		p := g.pin
		if !isGatewayCandidate(p.Tenant, p.Proposed) {
			return errors.New("the proposed name is not a gateway name of this organization")
		}

		p.Name, p.MemberID, p.Created = p.Proposed, p.ProposedID, p.ProposedCreated
		p.Proposed, p.ProposedID, p.ProposedCreated, p.PinnedMs = "", "", "", judgeNow().UnixMilli()
		name = p.Name
		f.put(p)
		return writeGatewayPins(path, f)
	})
	return name, err
}

// dropGroup removes every entry of the directory and organization of p.
func (f *gatewayPins) dropGroup(p gatewayPin) {
	kept := f.Pins[:0:0]
	for _, e := range f.Pins {
		if !(SameDirectory(e.Directory, p.Directory) && e.Tenant == p.Tenant) {
			kept = append(kept, e)
		}
	}

	f.Pins = kept
}

// GatewayStatus says, in one line, what is pinned for env.
func GatewayStatus(env Env) string {
	g, state := readGatewayPins(gatewayPinPath(env)).lookup(env)
	switch state {
	case pinTrouble:
		return "the Slack gateway pin cannot be trusted (the file cannot be read, or two pins disagree): nothing is verified until a person runs parley gateway confirm in a terminal; then parley join pins the gateway again"
	case pinNone:
		return "no Slack gateway is pinned for this seat (parley join or parley arm pins it when the directory lists one)"
	}

	p := g.pin
	s := fmt.Sprintf("Slack gateway of %s: %s", p.Tenant, p.Name)
	if p.Proposed != "" {
		s += fmt.Sprintf("; the directory names %s now (another member): run parley gateway confirm in a terminal to accept it", p.Proposed)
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

	authOnce sync.Once
	auth     markAuth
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
	v := JudgeSlackPost(e, j.slug, j.gw, j.now())
	if v.Standing == StandingVerified {
		j.authOnce.Do(func() { j.auth = newMarkAuth(j.env) })
		v.Sig = j.auth.sign(cleanField(e.ID), v.Member, v.Right, v.Until.UTC().Format(untilLayout))
	}

	return v
}
