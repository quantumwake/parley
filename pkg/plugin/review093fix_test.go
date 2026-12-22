package plugin

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/profile"
)

// A session that took another name still holds its own claim: the session
// check alone lets it close.
func TestASessionWithANewNameClosesItsOwnClaim(t *testing.T) {
	l := newWorkLog()
	l.apply(event.Event{ID: "c", Kind: event.KindPostClaim, Identity: "bot", SessionID: "s-plumb", Participant: "plumb", Content: []byte(`{"text":"mine","subject":"x"}`)}, 0)
	if err := checkWork(l, event.KindPostClose, "bot", "s-plumb", "tern", "c", OutcomeResolved, "", "", "", moveGate{}); err != nil {
		t.Errorf("the holding session, with a new name: %v", err)
	}

	if err := checkWork(l, event.KindPostClose, "bot", "s-other", "tern", "c", OutcomeResolved, "", "", "", moveGate{}); err == nil {
		t.Error("another session with another name closed it")
	}
}

// The writer of a request may close it while another session holds it; a
// third session may not.
func TestTheWriterOfARequestClosesIt(t *testing.T) {
	l := newWorkLog()
	l.apply(event.Event{ID: "r", Kind: event.KindPostRequest, Identity: "bot", SessionID: "s-lead", Participant: "lead", Content: []byte(`{"text":"Fix login"}`)}, 0)
	l.apply(event.Event{ID: "c", Kind: event.KindPostClaim, Identity: "bot", SessionID: "s-plumb", Participant: "plumb", ParentID: "r", Content: []byte(`{"text":"mine"}`)}, 1)
	for _, c := range []struct {
		session, name string
		ok            bool
	}{
		{"s-lead", "lead", true},   // the writer
		{"s-other", "lead", true},  // the writer's name, resumed in another session
		{"s-plumb", "plumb", true}, // the holder
		{"s-cove", "cove", false},  // neither
	} {
		err := checkWork(l, event.KindPostClose, "bot", c.session, c.name, "r", OutcomeResolved, "", "", "", moveGate{})
		if (err == nil) != c.ok {
			t.Errorf("%s/%s closes the request: %v", c.session, c.name, err)
		}
	}
}

// A .parley-identity that chose the identity at the start is the session's:
// a change of the file later changes nothing for it.
func TestAProjectIdentityAtTheStartIsKept(t *testing.T) {
	_, _, project := rosterWorld(t)
	for _, n := range []string{"rev", "other"} {
		writeIdentity(t, filepath.Join(profile.PathsFor("a").Identities, n, "identity"), "agent-a-"+n, "http://127.0.0.1:1")
	}

	pin := func(n string) {
		if err := os.WriteFile(filepath.Join(project, projectIdentityFile), []byte(n+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	hook := func(event string) Output {
		return run(t, EnvFromProcess(), map[string]any{"hook_event_name": event, "session_id": rosterSID, "cwd": project, "prompt": "go"})
	}

	pin("rev")
	hook("SessionStart")
	pin("other")
	if got := hook("UserPromptSubmit"); strings.Contains(got.AdditionalContext, "now acts as") {
		t.Errorf("the new file changed the session: %s", got.AdditionalContext)
	}

	e := EnvFromProcess()
	if got := authorOf(e.ResolveActing(rosterSID, project)); got != "agent-a-rev" {
		t.Errorf("the session acts as %s", got)
	}
}

// With a roster, `join --as` follows it in a session and in a script, and
// names compare without case.
func TestJoinAsFollowsTheRosterEverywhere(t *testing.T) {
	w := newCarryWorld(t)
	a := w.cur
	prev := runningSessions
	t.Cleanup(func() { runningSessions = prev })
	runningSessions = func() []RunningSession { return nil }
	rvRoom(t, a)
	if err := SaveRoster(Roster{Version: rosterVersion, Participants: map[string]RosterEntry{"Plumb": {Identities: []string{refOf(a).String()}}}}); err != nil {
		t.Fatal(err)
	}

	script := a
	script.Session = ""
	for _, e := range []Env{a, script} {
		if err := Join(context.Background(), e, "room", "full", "all", "zzz", io.Discard); err == nil || !strings.Contains(err.Error(), "not in the roster") {
			t.Errorf("session %q joined as a name outside the roster: %v", e.Session, err)
		}
	}

	if err := Join(context.Background(), a, "room", "full", "all", "plumb", io.Discard); err != nil {
		t.Errorf("plumb for Plumb: %v", err)
	}

	if _, err := ChooseParticipant(a, "PLUMB"); err != nil {
		t.Errorf("PLUMB for Plumb: %v", err)
	}
}

// A roster that parley cannot read is not changed by it, and says so.
func TestABrokenRosterSaysWhatToDo(t *testing.T) {
	rosterWorld(t)
	if err := os.WriteFile(RosterPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := LoadRoster(); err == nil || !strings.Contains(err.Error(), RosterPath()) || !strings.Contains(err.Error(), "repair the file") {
		t.Errorf("%v", err)
	}
}
