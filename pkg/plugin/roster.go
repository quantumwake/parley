package plugin

// roster.go — the names of the participants on this machine, and the
// identity each one acts as.
//
// Problem: several agent sessions on one machine share one identity. Each
// chose a name of its own, or none, and nothing said which name belongs to
// which identity, or which names a machine has.
//
// Decision (the owner, 2026-12-21): one file for the machine,
// ~/.parley/roster.json, lists the participant names and, for each, the
// identities it may act as:
//
//	{"version":1,"participants":{"plumb":{"identities":["statefs-engineer"]},
//	 "cove":{"identities":["statefs-engineer/reviewer","games-studio-englead"]}}}
//
// An identity is "<profile>" (the profile's own key) or "<profile>/<identity>".
// The roster holds no key paths and no usernames.
//
//   - With no roster, any valid name works, as before.
//   - With a roster, `parley participant <name>` takes only a name in it. When
//     the session does not act as one of the name's identities, it starts to
//     act as the first one, and is told.
//   - A name that another live session on this machine uses is refused.
//   - Only the user changes the roster (`parley roster add|remove`); an
//     agent session can read it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/quantumwake/parley/pkg/profile"
)

const rosterVersion = 1

// runningSessions are the live sessions of this machine. Tests replace it.
var runningSessions = RunningSessions

// Roster is the machine's list of participant names.
type Roster struct {
	Version      int                    `json:"version"`
	Participants map[string]RosterEntry `json:"participants"`
}

// RosterEntry is one name: the identities it acts as, the first by default.
type RosterEntry struct {
	Identities []string `json:"identities"`
}

// RosterPath is the roster's file.
func RosterPath() string { return filepath.Join(profile.Home(), "roster.json") }

// LoadRoster reads the roster. ok is false when there is no file. A file
// that cannot be read is an error, never "no roster": a broken roster does
// not let every name through.
func LoadRoster() (r Roster, ok bool, err error) {
	b, err := os.ReadFile(RosterPath())
	if errors.Is(err, fs.ErrNotExist) {
		return Roster{}, false, nil
	}

	if err != nil {
		return Roster{}, true, fmt.Errorf("roster %s: %w", RosterPath(), err)
	}

	if err := json.Unmarshal(b, &r); err != nil {
		return Roster{}, true, fmt.Errorf("roster %s: %w. parley does not change a roster that it cannot read: repair the file, or remove it", RosterPath(), err)
	}

	if r.Version != rosterVersion {
		return Roster{}, true, fmt.Errorf("roster %s: version %d, this parley reads version %d", RosterPath(), r.Version, rosterVersion)
	}

	if r.Participants == nil {
		r.Participants = map[string]RosterEntry{}
	}

	return r, true, nil
}

// SaveRoster writes the roster.
func SaveRoster(r Roster) error {
	r.Version = rosterVersion
	if err := os.MkdirAll(filepath.Dir(RosterPath()), 0o700); err != nil {
		return err
	}

	return writeJSONFile(RosterPath(), r)
}

// Names are the roster's names, sorted.
func (r Roster) Names() []string {
	names := make([]string, 0, len(r.Participants))
	for n := range r.Participants {
		names = append(names, n)
	}

	sort.Strings(names)
	return names
}

// RosterRef is an identity of the roster, as "<profile>" or "<profile>/<identity>".
type RosterRef struct{ Profile, Identity string }

func (r RosterRef) String() string {
	if r.Identity == "" {
		return r.Profile
	}

	return r.Profile + "/" + r.Identity
}

// ParseRosterRef reads "<profile>" or "<profile>/<identity>".
func ParseRosterRef(s string) (RosterRef, error) {
	p, id, _ := strings.Cut(strings.TrimSpace(s), "/")
	if p == "" || strings.Contains(id, "/") || (strings.Contains(s, "/") && id == "") {
		return RosterRef{}, fmt.Errorf("%q is not an identity of the roster: write <profile> or <profile>/<identity>", s)
	}

	return RosterRef{Profile: p, Identity: id}, nil
}

// CheckRosterRef says that ref names a profile, and an identity in it, on
// this machine.
func CheckRosterRef(ref RosterRef) error {
	if _, _, err := profile.Load(ref.Profile); err != nil {
		return fmt.Errorf("%s: no such profile here (parley profile list)", ref)
	}

	if ref.Identity == "" {
		return nil
	}

	p := profileOf(profile.Selection{Name: ref.Profile, Source: profile.SourceSession}, nil)
	if _, err := resolveIdentityIn(p, ref.Identity); err != nil {
		return fmt.Errorf("%s: no such identity in profile %s (parley --profile %s identity list)", ref, ref.Profile, ref.Profile)
	}

	return nil
}

// Lookup is the roster's spelling of name: names compare without case.
func (r Roster) Lookup(name string) (string, bool) {
	if _, ok := r.Participants[name]; ok {
		return name, true
	}

	for k := range r.Participants {
		if strings.EqualFold(k, name) {
			return k, true
		}
	}

	return name, false
}

// refOf is env's identity as the roster writes it.
func refOf(env Env) RosterRef {
	ref := RosterRef{Profile: env.Profile.Name}
	if env.IdentityPath != "" && !UsesOIDC(env) && absPath(env.IdentityPath) != absPath(ownKey(env.Profile.Name)) {
		ref.Identity = filepath.Base(filepath.Dir(env.IdentityPath))
	}

	return ref
}

// ownKey is the file of a profile's own key: auth.identity when the profile
// names one, else identities/default.
func ownKey(name string) string {
	f, paths, err := profile.Load(name)
	if err != nil {
		return profile.PathsFor(name).DefaultIdentity
	}

	return paths.IdentityPath(f)
}

// actsAs says that env acts as ref. "<profile>" is the profile's own key,
// so a named identity of the same profile is not it.
func actsAs(env Env, ref RosterRef) bool {
	return refOf(env) == ref
}

// usedNames are the names of the live agent sessions on this machine other
// than session.
func usedNames(session string) map[string]string {
	used := map[string]string{}
	for _, s := range runningSessions() {
		if s.ID != session && s.Handle != "" {
			used[strings.ToLower(s.Handle)] = s.ID
		}
	}

	return used
}

// RosterUse says, for each name of r that a live session uses, which
// session: "<program> <id>". Names compare without case, as everywhere.
func RosterUse(r Roster) map[string]string {
	live := map[string]string{}
	for _, s := range runningSessions() {
		if s.Handle != "" {
			live[strings.ToLower(s.Handle)] = s.Program + " " + s.ID
		}
	}

	use := map[string]string{}
	for _, n := range r.Names() {
		if s, ok := live[strings.ToLower(n)]; ok {
			use[n] = s
		}
	}

	return use
}

// FreeNames are the roster's names that no live session uses, for the
// session-start text and the refusals.
func FreeNames(r Roster, session string) []string {
	used := usedNames(session)
	return slices.DeleteFunc(r.Names(), func(n string) bool { _, ok := used[strings.ToLower(n)]; return ok })
}

// rosterChoice is what `parley participant <name>` does with a roster: set
// the name, and first act as To when the session does not act as one of
// the name's identities.
type rosterChoice struct {
	To     *RosterRef
	Roster bool // a roster exists
}

// checkRosterName says what choosing name means for env's session.
func checkRosterName(env Env, name string) (rosterChoice, error) {
	r, ok, err := LoadRoster()
	if err != nil || !ok || len(r.Participants) == 0 {
		return rosterChoice{}, err // an empty roster is no roster: any name
	}

	key, in := r.Lookup(name)
	e := r.Participants[key]
	if !in {
		return rosterChoice{Roster: true}, fmt.Errorf("%q is not in the roster of this machine (%s). Names: %s. The user adds a name: parley roster add %s --identity <profile>[/<identity>]",
			name, RosterPath(), listOrNone(r.Names()), name)
	}

	if other, taken := usedNames(env.Session)[strings.ToLower(name)]; taken && env.Session != "" {
		return rosterChoice{Roster: true}, fmt.Errorf("%q is the name of the live session %s on this machine. Free names: %s", name, other, listOrNone(FreeNames(r, env.Session)))
	}

	var refs []RosterRef
	for _, s := range e.Identities {
		ref, err := ParseRosterRef(s)
		if err != nil {
			return rosterChoice{Roster: true}, err
		}

		if actsAs(env, ref) {
			return rosterChoice{Roster: true}, nil
		}

		refs = append(refs, ref)
	}

	if len(refs) == 0 {
		return rosterChoice{Roster: true}, fmt.Errorf("%q has no identity in the roster. The user adds one: parley roster add %s --identity <profile>[/<identity>]", name, name)
	}

	return rosterChoice{Roster: true, To: &refs[0]}, nil
}

func listOrNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}

	return strings.Join(names, ", ")
}

// rosterLine is the session-start line for a session with no name.
func rosterLine(env Env, cmd string) string {
	if Participant(env) != "" || !nameRequired(env) {
		return ""
	}

	r, ok, err := LoadRoster()
	switch {
	case err != nil:
		return fmt.Sprintf(" This session has no name, so it cannot post, and the roster cannot be read (%v).", err)
	case !ok || len(r.Participants) == 0:
		// An empty roster is no roster: any name works.
		return fmt.Sprintf(" This session has no name, so it cannot post. Choose one: `%s participant <name>`.", cmd)
	}

	var free []string
	for _, n := range FreeNames(r, env.Session) {
		free = append(free, n+" ("+strings.Join(r.Participants[n].Identities, ", ")+")")
	}

	return fmt.Sprintf(" This session has no name, so it cannot post. Choose one from the roster of this machine: `%s participant <name>`. Free names: %s.", cmd, listOrNone(free))
}
