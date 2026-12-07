package plugin

// delegate.go is `parley delegate`: a person's recorded allow for one
// agent session to write as an identity that is not its own (actas.go,
// design 11).
//
// A delegation names one session, one profile, and optionally one
// identity, channels and post kinds, and it ends. It lives in
// ~/.parley/delegations.json, mode 0600. Only a terminal records one: an
// agent session cannot allow itself. Anyone may revoke one.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/profile"
)

// Delegation bounds.
const (
	DelegationDefault = 8 * time.Hour
	DelegationMax     = 7 * 24 * time.Hour
)

// Delegation is one recorded allow.
type Delegation struct {
	ID       string    `json:"id"`
	Session  string    `json:"session"`
	Profile  string    `json:"profile"`
	Identity string    `json:"identity,omitempty"` // "" is the profile's identity, whichever it is
	Channels []string  `json:"channels,omitempty"` // "" is every channel
	Kinds    []string  `json:"kinds,omitempty"`    // post kinds, or other writes by name (join); "" is every write
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	From     string    `json:"from,omitempty"` // the terminal that recorded it
}

// Active says d still holds at now.
func (d Delegation) Active(now time.Time) bool { return now.Before(d.Expires) }

// String is d as `delegate list` and `whoami` print it.
func (d Delegation) String() string {
	s := fmt.Sprintf("%s  session %s  profile %s", d.ID, d.Session, d.Profile)
	if d.Identity != "" {
		s += "  identity " + d.Identity
	}

	s += "  channels " + orAll(d.Channels) + "  kinds " + orAll(d.Kinds)
	return s + "  until " + d.Expires.Local().Format("2006-01-02 15:04")
}

func orAll(list []string) string {
	if len(list) == 0 {
		return "all"
	}

	return strings.Join(list, ",")
}

// DelegationRequest is `parley delegate allow`.
type DelegationRequest struct {
	Session  string
	Profile  string
	Identity string
	Channels []string
	Kinds    []string
	For      time.Duration
}

// timeNow is the clock delegations read. Tests replace it.
var timeNow = time.Now

func delegationsPath() string { return filepath.Join(profile.Home(), "delegations.json") }

type delegationFile struct {
	Delegations []Delegation `json:"delegations"`
}

func readDelegations() []Delegation {
	b, err := os.ReadFile(delegationsPath())
	if err != nil {
		return nil
	}

	var f delegationFile
	if json.Unmarshal(b, &f) != nil {
		return nil
	}

	return f.Delegations
}

// writeDelegations keeps the active ones only: an ended delegation is
// never read again.
func writeDelegations(list []Delegation) error {
	now := timeNow()
	kept := []Delegation{}
	for _, d := range list {
		if d.Active(now) {
			kept = append(kept, d)
		}
	}

	return writeJSONFile(delegationsPath(), delegationFile{Delegations: kept})
}

// AllowDelegation records a delegation. It refuses in an agent session.
func AllowDelegation(req DelegationRequest) (Delegation, error) {
	if host := agentHost(); host != "" {
		return Delegation{}, fmt.Errorf("%w: this is an agent session (%s); an agent session cannot allow itself to act as another identity. The person runs parley delegate allow in their own terminal", ErrActAsRefused, host)
	}

	req.Session, req.Profile = strings.TrimSpace(req.Session), strings.TrimSpace(req.Profile)
	switch {
	case req.Session == "":
		return Delegation{}, errors.New("delegate allow needs --session <the agent session's id>; the refusal the agent printed names it")
	case req.Profile == "":
		return Delegation{}, errors.New("delegate allow needs --profile <name>")
	case req.For < 0 || req.For > DelegationMax:
		return Delegation{}, fmt.Errorf("delegate allow: --for must be at most %s", DelegationMax)
	}

	if req.Profile != profile.Legacy {
		if _, _, err := profile.Load(req.Profile); err != nil {
			return Delegation{}, fmt.Errorf("delegate allow: %w", err)
		}
	}

	if req.For == 0 {
		req.For = DelegationDefault
	}

	now := timeNow()
	d := Delegation{
		ID: newDelegationID(), Session: req.Session, Profile: req.Profile, Identity: strings.TrimSpace(req.Identity),
		Channels: cleanList(req.Channels), Kinds: kindList(req.Kinds), Created: now, Expires: now.Add(req.For),
	}
	d.From = terminalName()

	return d, writeDelegations(append(readDelegations(), d))
}

// terminalName names this terminal for the record (tty:ttys003).
var terminalName = func() string { return SeatName(Env{}, SessionFromEnv()) }

// Delegations are the active delegations, for one session or ("") all.
func Delegations(session string) []Delegation {
	now := timeNow()
	var out []Delegation
	for _, d := range readDelegations() {
		if d.Active(now) && (session == "" || d.Session == session) {
			out = append(out, d)
		}
	}

	return out
}

// RevokeDelegations ends the delegations with id, or every one for
// session, or (all) every one; it answers how many ended.
func RevokeDelegations(id, session string, all bool) (int, error) {
	if id == "" && session == "" && !all {
		return 0, errors.New("delegate revoke needs an id, --session <id>, or --all")
	}

	var kept []Delegation
	n := 0
	for _, d := range readDelegations() {
		if all || (id != "" && d.ID == id) || (session != "" && d.Session == session) {
			n++
			continue
		}

		kept = append(kept, d)
	}

	return n, writeDelegations(kept)
}

// matchDelegation finds an active delegation that covers this write.
func matchDelegation(sid string, env Env, cl Claims, in WriteIntent) (Delegation, bool) {
	if sid == "" {
		return Delegation{}, false
	}

	kind := in.Kind
	if in.Action != "post" {
		kind = in.Action
	}

	for _, d := range Delegations(sid) {
		if d.Profile != env.Profile.Label() && d.Profile != env.Profile.Name {
			continue
		}

		if d.Identity != "" && !strings.EqualFold(d.Identity, cl.Sub) && !strings.EqualFold(d.Identity, IdentityName(env)) && d.Identity != env.IdentityFlag {
			continue
		}

		if len(d.Channels) > 0 && !slices.ContainsFunc(d.Channels, func(c string) bool { return strings.EqualFold(c, strings.TrimSpace(in.Channel)) }) {
			continue
		}

		if len(d.Kinds) > 0 && !slices.Contains(d.Kinds, strings.ToLower(strings.TrimPrefix(kind, "post."))) {
			continue
		}

		return d, true
	}

	return Delegation{}, false
}

func cleanList(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}

	return out
}

func kindList(in []string) []string {
	out := cleanList(in)
	for i, k := range out {
		out[i] = strings.ToLower(strings.TrimPrefix(k, "post."))
	}

	return out
}

func newDelegationID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return "dlg-" + hex.EncodeToString(b)
}
