package plugin

// machine.go — everything about sign-in on this machine, as one tree.
//
// Problem: who acts here was spread over profile list, identity list,
// agent list, org list, whoami and auth status, each for one profile. A
// person with ten profiles could not see what they have, or how a profile,
// its identities, the roster and the live sessions fit together.
//
// Decision: one model, read from local files only (no network), that both
// `parley accounts` and the TUI draw:
//
//	This machine
//	├─ profile (directory, how it signs in, the machine default)
//	│   └─ identity (its username, the profile's own key or a named one,
//	│                the live sessions that act as it)
//	├─ roster: name → identities, and the live session that uses the name
//	└─ live sessions
//
// Everything in the tree is local to this machine, except the directory
// each profile talks to.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/quantumwake/parley/pkg/profile"
)

// MachineView is the tree.
type MachineView struct {
	Default   string // the machine default profile, "" when none
	Profiles  []ProfileView
	Roster    Roster
	HasRoster bool
	RosterErr error
	Sessions  []LiveSession
}

// ProfileView is one profile.
type ProfileView struct {
	Name       string
	Directory  string
	Auth       string // "oidc" (a person's sign-in) or "keypair" (keys)
	Tenant     string // the organization a sign-in acts in, when set
	Default    bool   // the machine default
	SignedIn   bool   // an oidc profile with a sign-in kept on this machine
	Identities []IdentityView
	Err        error // the profile cannot be read
}

// IdentityView is one key of a profile, or the sign-in of an oidc profile.
type IdentityView struct {
	Name     string // "default" for the profile's own key, else its name
	Username string
	Ref      string // as the roster writes it: <profile> or <profile>/<identity>
	Sessions []LiveSession
}

// LiveSession is an agent session that runs now, and what it acts as.
type LiveSession struct {
	RunningSession
	Profile string // the session's profile pin, "" when it has none
	Ref     string // the roster ref it acts as, when known
}

// Machine reads the tree from local files.
func Machine() MachineView {
	var m MachineView
	if b, ok := readPinFile(profile.DefaultPinPath()); ok {
		m.Default = b
	}

	m.Roster, m.HasRoster, m.RosterErr = LoadRoster()
	for _, s := range runningSessions() {
		ls := LiveSession{RunningSession: s}
		if r, ok := readActing(actingRecordPath(s.ID)); ok {
			ls.Profile, ls.Ref = r.Profile, refFromRecord(r)
		} else if env, ok := sessionEnv(s); ok {
			// A session from before the record: what parley would choose
			// for it now, from its pins and its folder.
			ls.Profile, ls.Ref = env.Profile.Name, refOf(env).String()
		}

		m.Sessions = append(m.Sessions, ls)
	}

	for _, name := range profile.List() {
		m.Profiles = append(m.Profiles, profileView(name, m.Default == name, m.Sessions))
	}

	sort.SliceStable(m.Profiles, func(i, j int) bool { return m.Profiles[i].Default && !m.Profiles[j].Default })
	return m
}

func profileView(name string, def bool, live []LiveSession) ProfileView {
	pv := ProfileView{Name: name, Default: def}
	f, paths, err := profile.Load(name)
	if err != nil {
		pv.Err = err
		return pv
	}

	pv.Directory, pv.Tenant, pv.Auth = f.Directory, f.Tenant, "keypair"
	if f.UsesOIDC() {
		pv.Auth = "oidc"
		_, statErr := os.Stat(filepath.Join(paths.TokenRoot, "tokens"))
		pv.SignedIn = statErr == nil
		// The account name from the last token exchange (defaulthandle.go's
		// cache): a local file, no network.
		var k kindRecord
		if b, err := os.ReadFile(filepath.Join(paths.Data, "identity-kind.json")); err == nil {
			_ = json.Unmarshal(b, &k)
		}

		pv.Identities = []IdentityView{{Name: "sign-in", Username: k.Identity, Ref: name, Sessions: sessionsFor(live, name)}}
		return pv
	}

	prof := profileOf(profile.Selection{Name: name, Source: profile.SourceSession}, nil)
	for _, id := range identitiesIn(prof, "") {
		iv := IdentityView{Name: id.Name, Username: id.Username, Ref: name}
		if absPath(id.Path) != absPath(paths.DefaultIdentity) {
			iv.Ref = name + "/" + id.Name
		} else {
			iv.Name = "default"
		}

		iv.Sessions = sessionsFor(live, iv.Ref)
		pv.Identities = append(pv.Identities, iv)
	}

	return pv
}

// sessionsFor are the live sessions that act as ref.
func sessionsFor(live []LiveSession, ref string) []LiveSession {
	var out []LiveSession
	for _, s := range live {
		if s.Ref == ref {
			out = append(out, s)
		}
	}

	return out
}

// refFromRecord is the roster ref of a session's record: its profile, and
// the identity directory when the key is a named one.
func refFromRecord(r actingRecord) string {
	if r.Profile == "" {
		return ""
	}

	_, paths, err := profile.Load(r.Profile)
	if err != nil {
		return r.Profile
	}

	key := r.Key[len(r.Profile):]
	if len(key) > 0 && key[0] == 0 {
		key = key[1:]
	}

	if key == "" || key == "oidc" || absPath(key) == absPath(paths.DefaultIdentity) {
		return r.Profile
	}

	return r.Profile + "/" + filepath.Base(filepath.Dir(key))
}

// NameOf is the roster name that a live session uses, or its handle.
func (s LiveSession) NameOf() string { return s.Handle }

// readPinFile is the name in a pin file, when it holds one.
func readPinFile(path string) (string, bool) {
	if path == "" {
		return "", false
	}

	b, err := os.ReadFile(path)
	name := strings.TrimSpace(string(b))
	return name, err == nil && name != ""
}

// sessionEnv is what a live session acts as, by the same ladder as a hook:
// its session pin, its folder's pins, the machine default.
func sessionEnv(s RunningSession) (Env, bool) {
	sel, err := profile.Select(profile.Inputs{Session: s.ID, CWD: s.Dir})
	if err != nil || sel.Legacy() {
		return Env{}, false
	}

	env := envFromProfile(profileOf(sel, nil))
	env, _ = env.ActingPin(s.ID, s.Dir)
	return env, env.Refused == nil
}

// NameView is one name on this machine: a name that a live session uses, a
// name in the roster, or both.
type NameView struct {
	Name     string
	ActsAs   []string      // the roster's identities, else what its sessions act as
	Reserved bool          // in the roster: only the identities it names may take it
	Live     []LiveSession // the live sessions that use it now
}

// Names are the names of this machine, by name. They need no step of the
// user: a name shows when a session takes it. The roster adds the names that
// the user reserved, free or not.
func (m MachineView) Names() []NameView {
	byKey := map[string]*NameView{}
	var order []string
	get := func(name string) *NameView {
		k := strings.ToLower(name)
		if v, ok := byKey[k]; ok {
			return v
		}

		byKey[k] = &NameView{Name: name}
		order = append(order, k)
		return byKey[k]
	}

	if m.RosterErr == nil {
		for _, n := range m.Roster.Names() {
			v := get(n)
			v.Reserved, v.ActsAs = true, slices.Clone(m.Roster.Participants[n].Identities)
		}
	}

	for _, s := range m.Sessions {
		if s.Handle == "" {
			continue
		}

		v := get(s.Handle)
		v.Live = append(v.Live, s)
		if !v.Reserved && s.Ref != "" && !slices.Contains(v.ActsAs, s.Ref) {
			v.ActsAs = append(v.ActsAs, s.Ref)
		}
	}

	sort.Strings(order)
	out := make([]NameView, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}

	return out
}
