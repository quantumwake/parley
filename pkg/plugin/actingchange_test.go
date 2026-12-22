package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/profile"
)

// A name does not follow a change of identity: the session has no name
// again, and is told once.
func TestANameDoesNotFollowAChangeOfIdentity(t *testing.T) {
	w := newCarryWorld(t)
	ctx := context.Background()
	if _, err := SetParticipant(w.old, "plumb"); err != nil {
		t.Fatal(err)
	}

	if _, err := SetParticipant(w.cur, "cove"); err != nil { // a name from an earlier time here
		t.Fatal(err)
	}

	writeActing(carrySID, recordOf(w.old, "the profile machine default"))
	followActing(w.old, "the profile machine default")
	if n := actingNotice(ctx, w.old, false); n != "" {
		t.Fatalf("no change, and a notice: %q", n)
	}

	followActing(w.cur, "/p/.parley-profile")
	if got := Participant(w.cur); got != "" {
		t.Fatalf("a name after the change: %q", got)
	}

	n := actingNotice(ctx, w.cur, false)
	for _, want := range []string{"this session now acts as acct-krasaee-3b36f1ecf177 (profile new), because of /p/.parley-profile.",
		"Before, it acted as legacy-agent (profile ", "Its name did not follow", "parley participant <name>"} {
		if !strings.Contains(n, want) {
			t.Errorf("the notice has no %q:\n%s", want, n)
		}
	}

	followActing(w.cur, "/p/.parley-profile")
	if n := actingNotice(ctx, w.cur, false); n != "" {
		t.Errorf("a second notice: %q", n)
	}
}

// --profile or --identity on one command is not a change of the session.
func TestAFlagOfOneCommandIsNoChange(t *testing.T) {
	w := newCarryWorld(t)
	writeActing(carrySID, recordOf(w.old, "a"))
	for _, change := range []func(*Env){
		func(e *Env) { e.Profile.Source = profile.SourceFlag },
		func(e *Env) { e.IdentityFlag = "other" },
	} {
		e := w.cur
		change(&e)
		followActing(e, "b")
		if r, _ := readActing(actingRecordPath(carrySID)); r.Key != actingKey(w.old) {
			t.Errorf("a flag changed the record: %+v", r)
		}
	}
}

// No name, no post: every session in an agent host, a person's sign-in
// too. A script is not changed.
func TestNoNameNoPost(t *testing.T) {
	w := newCarryWorld(t)
	prev := agentHost
	t.Cleanup(func() { agentHost = prev })
	agentHost = func() string { return "claude-code" }
	err := needName(w.cur, "")
	if !errors.Is(err, ErrNoName) || !strings.Contains(err.Error(), "parley participant <name>") || !strings.Contains(err.Error(), "acct-krasaee-3b36f1ecf177") {
		t.Errorf("no name: %v", err)
	}

	if err := needName(w.cur, "cove"); err != nil {
		t.Errorf("a name: %v", err)
	}

	person := w.cur
	person.Profile.File.Auth.Kind = profile.AuthOIDC
	if err := needName(person, ""); !errors.Is(err, ErrNoName) {
		t.Errorf("a person's sign-in: %v", err)
	}

	agentHost = func() string { return "" }
	if err := needName(w.cur, ""); err != nil {
		t.Errorf("a script: %v", err)
	}
}

// A name an older parley made from the folder is no name.
func TestAFolderNameIsNoName(t *testing.T) {
	w := newCarryWorld(t)
	a := w.channel("alpha", 1)
	carryFollow(t, w.cur, "alpha", a, "full", 0)
	if _, err := SetParticipant(w.cur, "statefs"); err != nil {
		t.Fatal(err)
	}

	if err := writeMarker(autoHandlePath(w.cur)); err != nil {
		t.Fatal(err)
	}

	dropFolderName(w.cur)
	if got := ParticipantFor(w.cur, a); got != "" {
		t.Errorf("the folder name stays: %q", got)
	}

	if _, err := SetParticipant(w.cur, "plumb"); err != nil {
		t.Fatal(err)
	}

	dropFolderName(w.cur)
	if got := ParticipantFor(w.cur, a); got != "plumb" {
		t.Errorf("a chosen name went: %q", got)
	}
}

// rosterWorld is two profiles: a (its own key) and b (its own key and the
// identity reviewer), and the default a.
func rosterWorld(t *testing.T) (a, b Env, project string) {
	t.Helper()
	profileWorld(t)
	makeProfile(t, "a", "http://127.0.0.1:1", nil)
	makeProfile(t, "b", "http://127.0.0.1:1", nil)
	writeIdentity(t, profile.PathsFor("a").DefaultIdentity, "agent-a", "http://127.0.0.1:1")
	writeIdentity(t, profile.PathsFor("b").DefaultIdentity, "agent-b", "http://127.0.0.1:1")
	writeIdentity(t, filepath.Join(profile.PathsFor("b").Identities, "reviewer", "identity"), "agent-b-reviewer", "http://127.0.0.1:1")
	if err := profile.UseDefault("a"); err != nil {
		t.Fatal(err)
	}

	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Chdir(project)
	prev := runningSessions
	t.Cleanup(func() { runningSessions = prev })
	runningSessions = func() []RunningSession { return nil }
	a = EnvFromProcess()
	a.Session = rosterSID
	b = envFromProfile(profileOf(profile.Selection{Name: "b", Source: profile.SourceSession}, nil))
	b.Session = rosterSID
	return a, b, project
}

const rosterSID = "b88576ad-0000-4000-8000-0000000000bb"

// The identity of a session is fixed at its start: a pin that appears later
// changes nothing for it.
func TestTheIdentityOfASessionIsFixedAtItsStart(t *testing.T) {
	_, _, project := rosterWorld(t)
	hook := func(event string) Output {
		// Self is a program that does nothing: with the test binary, the
		// hook's capture daemon would be the test binary, which runs this
		// test again, and so on.
		env := EnvFromProcess()
		env.Self = "/usr/bin/true"
		return run(t, env, map[string]any{"hook_event_name": event, "session_id": rosterSID, "cwd": project, "prompt": "go"})
	}

	hook("SessionStart")
	if err := os.WriteFile(filepath.Join(project, profile.ProjectFile), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	hook("PostToolUse")
	got := hook("UserPromptSubmit")
	if strings.Contains(got.AdditionalContext, "now acts as") {
		t.Errorf("the pin changed the session: %s", got.AdditionalContext)
	}

	setProfileHints(rosterSID, project)
	defer setProfileHints("", "")
	if p := CurrentProfile(); p.Name != "a" {
		t.Errorf("the session acts in profile %s", p.Name)
	}

	// The next session gets the pin.
	setProfileHints("b88576ad-0000-4000-8000-0000000000cc", project)
	if p := CurrentProfile(); p.Name != "b" {
		t.Errorf("a new session acts in profile %s", p.Name)
	}
}

// The roster: no file, any name; a file, its names only, and the name's
// identity.
func TestTheRoster(t *testing.T) {
	a, _, _ := rosterWorld(t)
	if _, err := ChooseParticipant(a, "anyone"); err != nil {
		t.Fatalf("no roster: %v", err)
	}

	r := Roster{Participants: map[string]RosterEntry{
		"plumb": {Identities: []string{"a"}},
		"cove":  {Identities: []string{"b/reviewer", "a"}},
		"tern":  {Identities: []string{"b/reviewer"}},
	}}
	if err := SaveRoster(r); err != nil {
		t.Fatal(err)
	}

	_, err := ChooseParticipant(a, "zed")
	if err == nil || !strings.Contains(err.Error(), "not in the roster") || !strings.Contains(err.Error(), "cove, plumb, tern") || !strings.Contains(err.Error(), "parley roster add zed") {
		t.Errorf("a name outside the roster: %v", err)
	}

	c, err := ChooseParticipant(a, "plumb")
	if err != nil || c.Now != "" || Participant(c.Env) != "plumb" {
		t.Errorf("plumb: %+v %v", c, err)
	}

	// cove may act as a: the session stays a.
	if c, err := ChooseParticipant(a, "cove"); err != nil || c.Now != "" {
		t.Errorf("cove: %+v %v", c, err)
	}

	// tern acts as b/reviewer only: the session starts to act as it.
	c, err = ChooseParticipant(a, "tern")
	if err != nil || c.Now != "b/reviewer" || Participant(c.Env) != "tern" || c.Env.Profile.Name != "b" || !strings.HasSuffix(c.Env.IdentityPath, filepath.Join("reviewer", "identity")) {
		t.Fatalf("tern: %+v %v", c, err)
	}

	if r, _ := readActing(actingRecordPath(rosterSID)); r.Key != actingKey(c.Env) || !r.Told {
		t.Errorf("the record after tern: %+v", r)
	}

	// A name in use by another live session is refused.
	runningSessions = func() []RunningSession { return []RunningSession{{ID: "other", Handle: "plumb"}} }
	if _, err := ChooseParticipant(a, "plumb"); err == nil || !strings.Contains(err.Error(), "live session other") || !strings.Contains(err.Error(), "Free names: cove, tern") {
		t.Errorf("a name in use: %v", err)
	}

	// A roster that cannot be read lets no name through.
	if err := os.WriteFile(RosterPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := ChooseParticipant(a, "plumb"); err == nil {
		t.Error("a broken roster let a name through")
	}
}

func TestARosterRef(t *testing.T) {
	for in, want := range map[string]string{"a": "a", "a/r": "a/r", " b ": "b"} {
		if r, err := ParseRosterRef(in); err != nil || r.String() != want {
			t.Errorf("%q: %v %v", in, r, err)
		}
	}

	for _, bad := range []string{"", "/r", "a/", "a/b/c"} {
		if _, err := ParseRosterRef(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

// Two named sessions on one key cannot move or close each other's claims.
// A resumed session with the same name can, and so can a claim from before
// sessions and names.
func TestTwoSessionsOfOneKeyHoldTheirOwnWork(t *testing.T) {
	l := newWorkLog()
	l.apply(event.Event{ID: "r", Kind: event.KindPostRequest, Identity: "bot", SessionID: "s-req", Participant: "lead", Content: []byte(`{"text":"Fix login"}`)}, 0)
	l.apply(event.Event{ID: "c", Kind: event.KindPostClaim, Identity: "bot", SessionID: "s-plumb", Participant: "plumb", ParentID: "r", Content: []byte(`{"text":"mine"}`)}, 1)
	for _, k := range []event.Kind{event.KindPostClose, event.KindPostMove} {
		stage := ""
		if k == event.KindPostMove {
			stage = "review"
		}

		outcome := ""
		if k == event.KindPostClose {
			outcome = OutcomeResolved
		}

		err := checkWork(l, k, "bot", "s-cove", "cove", "c", outcome, "", stage, "", moveGate{})
		if err == nil || !strings.Contains(err.Error(), "in another session") {
			t.Errorf("%s by cove: %v", k, err)
		}

		if err := checkWork(l, k, "bot", "s-plumb", "plumb", "c", outcome, "", stage, "", moveGate{}); err != nil {
			t.Errorf("%s by plumb: %v", k, err)
		}

		if err := checkWork(l, k, "bot", "s-plumb-resumed", "plumb", "c", outcome, "", stage, "", moveGate{}); err != nil {
			t.Errorf("%s by plumb, resumed: %v", k, err)
		}
	}

	old := newWorkLog()
	old.apply(event.Event{ID: "r", Kind: event.KindPostRequest, Identity: "bot", Content: []byte(`{"text":"Fix login"}`)}, 0)
	old.apply(event.Event{ID: "c", Kind: event.KindPostClaim, Identity: "bot", ParentID: "r", Content: []byte(`{"text":"mine"}`)}, 1)
	if err := checkWork(old, event.KindPostClose, "bot", "s-cove", "cove", "c", OutcomeResolved, "", "", "", moveGate{}); err != nil {
		t.Errorf("a claim from before names: %v", err)
	}
}
