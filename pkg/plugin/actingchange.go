package plugin

// actingchange.go — a session keeps the identity it started with, and needs
// a name to write.
//
// Problem: a pin file (.parley-profile, .parley-identity) that appeared in
// the folder of a live session made it act as another identity at its next
// hook or command. Nothing told the session, and its name stayed behind in
// the old profile's folder: its posts showed the bare identity and looked
// like those of another session.
//
// Decision (the owner, 2026-12-21):
//
//   - The identity of a session is fixed when parley first sees it (its
//     start, or its first hook): parley pins the profile and, when a project
//     file chose it, the identity to the session. A pin that appears later
//     changes nothing for the open session; the next session gets it.
//   - Only an explicit `identity use --session`, `profile use --session` or
//     `parley participant <name>` (the roster, roster.go) changes it.
//   - When the identity changes anyway, the name does not follow: the session
//     has no name again, and is told once (its next start or prompt, or its
//     next `parley post`).
//   - No name, no post: a session in an agent host cannot write to a
//     conversation without a name (needName). A script is not changed.
//
// The record is ~/.parley/sessions/<id>/acts-as.json, one for the machine,
// not for a profile.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/profile"
)

// actingRecord is what a session acts as.
type actingRecord struct {
	Key     string `json:"key"` // actingKey: the profile and the key file
	Profile string `json:"profile"`
	Who     string `json:"who"`
	Data    string `json:"data"`
	By      string `json:"by,omitempty"` // what chose it, in words
	AtMs    int64  `json:"at_ms"`

	// A change that the session has not been told yet.
	Told   bool   `json:"told"`
	Before string `json:"before,omitempty"` // who it acted as, and in which profile
}

func actingRecordPath(session string) string { return profile.SessionFile(session, "acts-as.json") }

func readActing(path string) (actingRecord, bool) {
	var r actingRecord
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &r) != nil || r.Key == "" {
		return actingRecord{}, false
	}

	return r, true
}

func recordOf(env Env, by string) actingRecord {
	return actingRecord{Key: actingKey(env), Profile: env.Profile.Label(), Who: authorOf(env), Data: env.DataDir, By: by, AtMs: time.Now().UnixMilli(), Told: true}
}

func writeActing(session string, r actingRecord) {
	path := actingRecordPath(session)
	if path == "" {
		return
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		_ = writeJSONFile(path, r)
	}
}

// chosenBy says in words what chose env's identity: the pin file, the
// variable or the flag. pinnedBy is ActingPin's answer.
func chosenBy(env Env, pinnedBy, cwd string) string {
	switch {
	case env.IdentityFlag != "":
		return "--identity " + env.IdentityFlag
	case pinnedBy == PinnedByProject:
		return filepath.Join(cwd, projectIdentityFile)
	case pinnedBy != "":
		return "the identity " + pinnedBy
	case env.Profile.Pin != "":
		return env.Profile.Pin
	case env.Profile.Source != "":
		return "the profile " + string(env.Profile.Source)
	}

	return "the profile's own identity"
}

// whyActing is chosenBy for a command, which did not keep ActingPin's answer.
func whyActing(env Env, cwd string) string {
	_, by := env.ActingPin(env.Session, cwd)
	return chosenBy(env, by, cwd)
}

// holdStart fixes the identity of a session that parley sees for the first
// time: its profile (legacy too) and its identity are pinned to the
// session, so a pin that appears later does not change it. What the
// session's own pins or the environment chose is left as it is.
func holdStart(env Env, pinnedBy, cwd string) {
	if !carryWanted(env) || switchedBy(env) != "" {
		return
	}

	if _, ok := readActing(actingRecordPath(env.Session)); ok {
		return
	}

	if env.Profile.Source != profile.SourceSession && env.Profile.Source != profile.SourceEnv {
		name := env.Profile.Name
		if !env.Profile.Named() {
			name = profile.Legacy
		}

		if err := profile.PinSession(env.Session, name); err != nil {
			logLine(env, "hold-start", err.Error())
		}
	}

	if pinnedBy != PinnedBySession && pinnedBy != PinnedByEnv && !UsesOIDC(env) && env.IdentityPath != "" {
		if err := PinSessionIdentity(env, env.Session, env.IdentityPath); err != nil {
			logLine(env, "hold-start", err.Error())
		}
	}

	writeActing(env.Session, recordOf(env, chosenBy(env, pinnedBy, cwd)))
}

// followActing notes a change of what env's session acts as: the name does
// not follow, and the notice waits for actingNotice. The common call is one
// file read.
func followActing(env Env, by string) {
	if !carryWanted(env) || switchedBy(env) != "" {
		return // a flag of one command is not a change of the session
	}

	old, ok := readActing(actingRecordPath(env.Session))
	if !ok || old.Key == actingKey(env) {
		return
	}

	now := recordOf(env, by)
	now.Told, now.Before = false, old.Who+" (profile "+old.Profile+")"
	if !old.Told { // two changes before the session heard of the first
		now.Before = old.Before
	}

	clearName(env)
	writeActing(env.Session, now)
}

// clearName takes away the session's name in env's data folder: its own and
// the one each followed conversation carries.
func clearName(env Env) {
	for _, p := range []string{handleFile(env), autoHandlePath(env)} {
		if p != "" {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				logLine(env, "clear-name", err.Error())
			}
		}
	}

	for _, s := range Subscriptions(env) {
		if s.Participant == "" {
			continue
		}

		s.Participant = ""
		if err := placeSub(env, s); err != nil {
			logLine(env, "clear-name", err.Error())
		}
	}
}

// rawHandle is the handle file as written, also a folder default.
func rawHandle(env Env) string {
	path := handleFile(env)
	if path == "" {
		return ""
	}

	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}

// dropFolderName takes away a default name that an older parley made from
// the folder (participant.auto): the same for every session in that folder,
// it tells nobody apart.
func dropFolderName(env Env) {
	if env.Session != "" && markerSet(autoHandlePath(env)) {
		clearName(env)
	}
}

// actingNotice is the change in plain words, said once.
func actingNotice(ctx context.Context, env Env, carry bool) string {
	path := actingRecordPath(env.Session)
	r, ok := readActing(path)
	if !ok || r.Told || r.Key != actingKey(env) {
		return ""
	}

	// The channels and the armed state follow a change of profile; the
	// name does not (carry.go).
	carried := ""
	if carry {
		cctx, cancel := context.WithTimeout(ctx, 2*carryCheckBudget)
		carryProfileState(cctx, env)
		cancel()
		carried = carryNotice(env)
	}

	r.Told = true
	if writeJSONFile(path, r) != nil {
		return ""
	}

	s := fmt.Sprintf("parley: this session now acts as %s (profile %s), because of %s. Before, it acted as %s.", r.Who, r.Profile, r.By, r.Before)
	if name := Participant(env); name != "" {
		s += " Its name here is " + name + "."
	} else {
		s += " Its name did not follow, so it has no name now and cannot post: choose one with `parley participant <name>`."
	}

	return s + carried + " "
}

// ErrNoName refuses a write to a conversation from a session with no name.
var ErrNoName = errors.New("this session has no name")

// nameRequired says env's writes need a name: a session in an agent host,
// a person's sign-in too. A script has no session to name.
func nameRequired(env Env) bool {
	return agentHost() != "" && env.Session != "" && !isViewer(env)
}

// needName refuses a write that would show only the identity.
func needName(env Env, participant string) error {
	if strings.TrimSpace(participant) != "" || !nameRequired(env) {
		return nil
	}

	free := ""
	if r, ok, err := LoadRoster(); err == nil && ok && len(r.Participants) > 0 {
		free = " Free names in the roster: " + listOrNone(FreeNames(r, env.Session)) + "."
	}

	return fmt.Errorf("%w, so its posts would look like those of every other session of %s. Choose one, then write again: parley participant <name>.%s", ErrNoName, authorOf(env), free)
}

// postNotice tells a command about a change of its session, on stderr. The
// next prompt then does not say it again.
func postNotice(ctx context.Context, env Env) {
	cwd, _ := os.Getwd()
	followActing(env, whyActing(env, cwd))
	if s := actingNotice(ctx, env, false); s != "" {
		fmt.Fprintln(os.Stderr, strings.TrimSpace(s))
	}
}

// Chosen is what ChooseParticipant did.
type Chosen struct {
	Env     Env    // the session as it acts now
	Updated int    // followed conversations that took the name
	Now     string // the identity the roster made the session act as, "" when it did not change
}

// ChooseParticipant gives env's session the name. With a roster, the name
// must be in it, free, and the session acts as one of its identities: when
// it does not, it starts to act as the name's first identity.
func ChooseParticipant(env Env, name string) (Chosen, error) {
	name = strings.TrimSpace(name)
	if err := ValidHandle(name); err != nil {
		return Chosen{}, err
	}

	if env.Session == "" {
		return Chosen{}, errNoSession
	}

	choice, err := checkRosterName(env, name)
	if err != nil {
		return Chosen{}, err
	}

	out := Chosen{Env: env}
	if choice.To != nil {
		next, err := actAsRef(env, *choice.To)
		if err != nil {
			return Chosen{}, err
		}

		out.Env, out.Now = next, choice.To.String()
	}

	// A change of identity not yet noted is noted now, before the name is
	// set: the next post must not take the new name away (followActing).
	cwd, _ := os.Getwd()
	followActing(out.Env, whyActing(out.Env, cwd))
	out.Updated, err = SetParticipant(out.Env, name)
	return out, err
}

// actAsRef makes the session act as ref: its profile pin, its identity pin,
// and the record, so the change is no surprise to the next hook.
func actAsRef(env Env, ref RosterRef) (Env, error) {
	if err := CheckRosterRef(ref); err != nil {
		return env, err
	}

	if err := profile.PinSession(env.Session, ref.Profile); err != nil {
		return env, err
	}

	sel := profile.Selection{Name: ref.Profile, Source: profile.SourceSession, Pin: profile.SessionPinPath(env.Session)}
	next := envFromProfile(profileOf(sel, nil))
	next.Session = env.Session
	// "<profile>" is the profile's own key, pinned like any other: a
	// .parley-identity in the folder must not choose another one.
	id := ref.Identity
	if id == "" {
		id = ownKey(ref.Profile)
	}

	if err := PinSessionIdentity(next, env.Session, id); err != nil {
		return env, err
	}

	cwd, _ := os.Getwd()
	next = next.ResolveActing(env.Session, cwd)
	writeActing(env.Session, recordOf(next, "the roster"))
	return next, nil
}
