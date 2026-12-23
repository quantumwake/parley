package plugin

// review093_test.go — the independent review of 0.9.3 (champion, @2040): rule 2, the roster, and work per session.

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/profile"
)

func rvNoDaemon(t *testing.T) {
	t.Helper()
	prev := daemonSpawn
	t.Cleanup(func() { daemonSpawn = prev })
	daemonSpawn = func(Env, Input) error { return nil }
}

func rvAgentHost(t *testing.T) {
	t.Helper()
	prev := agentHost
	t.Cleanup(func() { agentHost = prev })
	agentHost = func() string { return "claude-code" }
}

func rvRoom(t *testing.T, envs ...Env) string {
	t.Helper()
	ctx := context.Background()
	if err := CreateShared(ctx, envs[0], "room", "", nil, io.Discard); err != nil {
		t.Fatal(err)
	}

	for _, e := range envs {
		if err := Join(ctx, e, "room", "full", "all", "", io.Discard); err != nil {
			t.Fatal(err)
		}
	}

	id, _ := followedAs(envs[0], "room")
	return id.ID
}

func rvRows(t *testing.T, env Env, id string) []event.Event {
	t.Helper()
	st, err := StoreFromEnv(env)
	if err != nil {
		t.Fatal(err)
	}

	var out []event.Event
	for e, err := range st.Scan(context.Background(), id, 0, 0) {
		if err != nil {
			t.Fatal(err)
		}

		out = append(out, e)
	}

	return out
}

// INVARIANT: one identity, many participants. Two named sessions on one key
// both post, both hold their own work, and each closes its own.
func TestRV_Invariant_TwoNamedSessionsOnOneKey(t *testing.T) {
	w := newCarryWorld(t)
	rvAgentHost(t)
	ctx := context.Background()
	s1 := w.cur
	s2 := w.cur
	s2.Session = "c99576ad-0000-4000-8000-0000000000cc"
	id := rvRoom(t, s1, s2)
	if _, err := ChooseParticipant(s1, "plumb"); err != nil {
		t.Fatal(err)
	}

	if _, err := ChooseParticipant(s2, "cove"); err != nil {
		t.Fatal(err)
	}

	for _, e := range []Env{s1, s2} {
		if err := Post(ctx, e, "room", "comment", "hello", "", "", nil, io.Discard); err != nil {
			t.Fatalf("post by %s: %v", Participant(e), err)
		}

		if err := Post(ctx, e, "room", "claim", "my work", "", "", nil, io.Discard, WithSubject("branch-"+Participant(e))); err != nil {
			t.Fatalf("claim by %s: %v", Participant(e), err)
		}
	}

	claims := map[string]string{}
	for _, e := range rvRows(t, s1, id) {
		if e.Kind == event.KindPostClaim {
			claims[e.Participant] = e.ID
		}
	}

	if len(claims) != 2 {
		t.Fatalf("claims: %v", claims)
	}

	// Each is refused the other's, and can close its own.
	if err := Post(ctx, s2, "room", "close", "done", "", claims["plumb"], nil, io.Discard, WithOutcome(OutcomeResolved)); err == nil || !strings.Contains(err.Error(), "another session") {
		t.Errorf("cove closes plumb's claim: %v", err)
	}

	if err := Post(ctx, s1, "room", "close", "done", "", claims["plumb"], nil, io.Discard, WithOutcome(OutcomeResolved)); err != nil {
		t.Errorf("plumb closes its own: %v", err)
	}

	if err := Post(ctx, s2, "room", "close", "done", "", claims["cove"], nil, io.Discard, WithOutcome(OutcomeResolved)); err != nil {
		t.Errorf("cove closes its own: %v", err)
	}

	// Both still post after that.
	for _, e := range []Env{s1, s2} {
		if err := Post(ctx, e, "room", "comment", "again", "", "", nil, io.Discard); err != nil {
			t.Fatalf("post by %s: %v", Participant(e), err)
		}
	}
}

// RULE 2: after a change of identity the name does not follow. The first
// post after the change must be refused; it must not go out under the old name.
func TestRV_FirstPostAfterAChangeMustNotCarryTheOldName(t *testing.T) {
	w := newCarryWorld(t)
	rvAgentHost(t)
	ctx := context.Background()
	id := rvRoom(t, w.cur)
	if _, err := SetParticipant(w.cur, "plumb"); err != nil { // the name it had as the old identity, in this folder
		t.Fatal(err)
	}

	// The session acted as the old identity; now it acts as w.cur. No hook ran since.
	writeActing(carrySID, recordOf(w.old, "the profile machine default"))
	err := Post(ctx, w.cur, "room", "comment", "hello", "", "", nil, io.Discard)
	if !errors.Is(err, ErrNoName) {
		t.Errorf("the first post after the change was not refused: %v", err)
	}

	for _, e := range rvRows(t, w.cur, id) {
		if e.Kind == event.KindPostComment && e.Participant != "" {
			t.Errorf("a post went out as the new identity %s under the old name %q", e.Identity, e.Participant)
		}
	}
}

// After a change, the session chooses a name. That name must hold.
func TestRV_ANameChosenAfterAChangeHolds(t *testing.T) {
	w := newCarryWorld(t)
	rvAgentHost(t)
	ctx := context.Background()
	rvRoom(t, w.cur)
	writeActing(carrySID, recordOf(w.old, "the profile machine default")) // `identity use --session` just ran; no hook since
	if _, err := ChooseParticipant(w.cur, "cove"); err != nil {
		t.Fatal(err)
	}

	if err := Post(ctx, w.cur, "room", "comment", "one", "", "", nil, io.Discard); err != nil {
		t.Errorf("first post: %v", err)
	}

	if got := Participant(w.cur); got != "cove" {
		t.Errorf("the name chosen after the change is gone: %q", got)
	}

	if err := Post(ctx, w.cur, "room", "comment", "two", "", "", nil, io.Discard); err != nil {
		t.Errorf("second post: %v", err)
	}
}

// RULE 2: a .parley-identity that appears in a session that started with no
// identity pin changes nothing for that session.
func TestRV_AnIdentityPinThatAppearsLaterChangesNothing(t *testing.T) {
	rvNoDaemon(t)
	_, _, project := rosterWorld(t)
	writeIdentity(t, filepath.Join(profile.PathsFor("a").Identities, "rev", "identity"), "agent-a-rev", "http://127.0.0.1:1")
	hook := func(event string) Output {
		env := EnvFromProcess()
		env.Self = "/usr/bin/true" // never the test binary: the hook would start it as a daemon
		return run(t, env, map[string]any{"hook_event_name": event, "session_id": rosterSID, "cwd": project, "prompt": "go"})
	}

	hook("SessionStart")
	acting := func() string {
		e := EnvFromProcess()
		e.Session = rosterSID
		return authorOf(e.ResolveActing(rosterSID, project))
	}

	if got := acting(); got != "agent-a" {
		t.Fatalf("at the start it acts as %s", got)
	}

	if err := os.WriteFile(filepath.Join(project, projectIdentityFile), []byte("rev\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	hook("PostToolUse")
	got := hook("UserPromptSubmit")
	if strings.Contains(got.AdditionalContext, "now acts as") {
		t.Errorf("the pin changed the session: %s", got.AdditionalContext)
	}

	if got := acting(); got != "agent-a" {
		t.Errorf("after the pin appeared the session acts as %s", got)
	}
}

// RULE 2 on a machine with no profile chosen (legacy): a .parley-profile
// that appears later changes nothing for the open session.
func TestRV_AProfilePinThatAppearsLaterChangesNothing_Legacy(t *testing.T) {
	rvNoDaemon(t)
	home := profileWorld(t)
	writeLegacyConfig(t, Config{Directory: "http://127.0.0.1:1"})
	_ = home
	if err := os.MkdirAll(filepath.Dir(EnvFromProcess().IdentityPath), 0o700); err != nil {
		t.Fatal(err)
	}

	writeIdentity(t, EnvFromProcess().IdentityPath, "legacy-agent", "http://127.0.0.1:1")
	makeProfile(t, "b", "http://127.0.0.1:1", nil)
	writeIdentity(t, profile.PathsFor("b").DefaultIdentity, "agent-b", "http://127.0.0.1:1")
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Chdir(project)
	start := EnvFromProcess()
	if authorOf(start) == "" {
		t.Skipf("the legacy world has no identity at %s", start.IdentityPath)
	}

	hook := func(event string) Output {
		env := EnvFromProcess()
		env.Self = "/usr/bin/true" // never the test binary: the hook would start it as a daemon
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
	if p := CurrentProfile(); p.Name == "b" {
		t.Errorf("the open session acts in profile %s", p.Name)
	}
}

// RULE 6: another session of the same identity, with another name, must not
// end the holder's claimed work by closing the request instead of the claim.
func TestRV_OtherSessionClosesTheRequestOfAClaimedItem(t *testing.T) {
	l := newWorkLog()
	l.Apply(event.Event{ID: "r", Kind: event.KindPostRequest, Identity: "person", SessionID: "s-req", Participant: "lead", Content: []byte(`{"text":"Fix login"}`)}, 0)
	l.Apply(event.Event{ID: "c", Kind: event.KindPostClaim, Identity: "bot", SessionID: "s-plumb", Participant: "plumb", ParentID: "r", Content: []byte(`{"text":"mine"}`)}, 1)
	if err := checkWork(l, event.KindPostClose, "bot", "s-cove", "cove", "c", OutcomeResolved, "", "", "", moveGate{}); err == nil {
		t.Fatal("the close of the claim was not refused")
	}

	if err := checkWork(l, event.KindPostClose, "bot", "s-cove", "cove", "r", OutcomeResolved, "", "", "", moveGate{}); err == nil {
		t.Errorf("cove (not the requester, not the holding session) closed plumb's claimed work through the request")
	}
}

// ROSTER: a roster file with no names. `parley roster` says "any name
// works"; ChooseParticipant must agree.
func TestRV_AnEmptyRoster(t *testing.T) {
	a, _, _ := rosterWorld(t)
	if err := SaveRoster(Roster{}); err != nil {
		t.Fatal(err)
	}

	if _, err := ChooseParticipant(a, "anyone"); err != nil {
		t.Errorf("an empty roster (the state after `roster remove` of the last name): %v", err)
	}
}

// ROSTER: "<profile>" is the profile's own key. A profile whose own key is
// not identities/default (auth.identity) is still "<profile>".
func TestRV_ProfileRefWhenTheProfilesOwnKeyIsNotDefault(t *testing.T) {
	profileWorld(t)
	makeProfile(t, "a", "http://127.0.0.1:1", func(f *profile.File) { f.Auth.Identity = filepath.Join("identities", "bot", "identity") })
	writeIdentity(t, filepath.Join(profile.PathsFor("a").Identities, "bot", "identity"), "agent-a-bot", "http://127.0.0.1:1")
	if err := profile.UseDefault("a"); err != nil {
		t.Fatal(err)
	}

	prev := runningSessions
	t.Cleanup(func() { runningSessions = prev })
	runningSessions = func() []RunningSession { return nil }
	a := EnvFromProcess()
	a.Session = rosterSID
	if authorOf(a) != "agent-a-bot" {
		t.Skipf("the world acts as %q", authorOf(a))
	}

	if err := SaveRoster(Roster{Participants: map[string]RosterEntry{"plumb": {Identities: []string{"a"}}}}); err != nil {
		t.Fatal(err)
	}

	c, err := ChooseParticipant(a, "plumb")
	if err != nil {
		t.Fatal(err)
	}

	if c.Now != "" {
		t.Errorf("the session already acts as profile a's own key, and was told it now acts as %q", c.Now)
	}
}

// ROSTER refs: <profile> is not <profile>/<identity>, and a session that acts
// as b/reviewer keeps it when the name allows it.
func TestRV_RosterRefs(t *testing.T) {
	a, b, _ := rosterWorld(t)
	if err := SaveRoster(Roster{Participants: map[string]RosterEntry{
		"plumb": {Identities: []string{"b"}},
		"tern":  {Identities: []string{"b/reviewer"}},
		"bad":   {Identities: []string{"b/nosuch"}},
		"gone":  {Identities: []string{"nosuch"}},
	}}); err != nil {
		t.Fatal(err)
	}

	c, err := ChooseParticipant(a, "tern")
	if err != nil || c.Now != "b/reviewer" {
		t.Fatalf("tern: %+v %v", c.Now, err)
	}

	// Now as b/reviewer: plumb is b's own key, a switch.
	c2, err := ChooseParticipant(c.Env, "plumb")
	if err != nil || c2.Now != "b" || authorOf(c2.Env) != "agent-b" {
		t.Errorf("plumb from b/reviewer: now=%q author=%q err=%v", c2.Now, authorOf(c2.Env), err)
	}

	for _, n := range []string{"bad", "gone"} {
		before := Participant(b)
		if _, err := ChooseParticipant(c2.Env, n); err == nil {
			t.Errorf("%s: a ref that names nothing was taken", n)
		}

		if Participant(b) != before {
			t.Errorf("%s: the name changed on a refusal", n)
		}
	}
}

// ROSTER: "<profile>" under a .parley-identity in the folder. The session is
// told it acts as the profile's own key; it must then act as it.
func TestRV_RosterProfileRefUnderAProjectIdentityPin(t *testing.T) {
	_, _, project := rosterWorld(t)
	writeIdentity(t, filepath.Join(profile.PathsFor("a").Identities, "rev", "identity"), "agent-a-rev", "http://127.0.0.1:1")
	if err := os.WriteFile(filepath.Join(project, projectIdentityFile), []byte("rev\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	e := EnvFromProcess()
	e.Session = rosterSID
	e = e.ResolveActing(rosterSID, project)
	if authorOf(e) != "agent-a-rev" {
		t.Skipf("the world acts as %q", authorOf(e))
	}

	if err := SaveRoster(Roster{Participants: map[string]RosterEntry{"plumb": {Identities: []string{"a"}}}}); err != nil {
		t.Fatal(err)
	}

	c, err := ChooseParticipant(e, "plumb")
	if err != nil {
		t.Fatal(err)
	}

	if c.Now == "a" && authorOf(c.Env) != "agent-a" {
		t.Errorf("told it now acts as %q, and it acts as %s with the name plumb", c.Now, authorOf(c.Env))
	}
}
