package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
)

// N2: the closer that is of another identity than the holder keeps the
// rules for its own request. The owner writes a request as lodestar in one
// session and closes it as champion in another: no refusal.
func TestTheRequesterOfAnotherIdentityClosesItsRequest(t *testing.T) {
	l := newWorkLog()
	l.Apply(event.Event{ID: "r", Kind: event.KindPostRequest, Identity: "owner", SessionID: "s-a", Participant: "lodestar", Content: []byte(`{"text":"Fix login"}`)}, 0)
	l.Apply(event.Event{ID: "c", Kind: event.KindPostClaim, Identity: "bot", SessionID: "s-plumb", Participant: "plumb", ParentID: "r", Content: []byte(`{"text":"mine"}`)}, 1)
	for _, o := range []string{OutcomeResolved, OutcomeDropped} {
		if err := checkWork(l, event.KindPostClose, "owner", "s-b", "champion", "r", o, "", "", "", moveGate{}); err != nil {
			t.Errorf("the owner closes its own request (%s): %v", o, err)
		}
	}

	// The holder's identity in a third session is still refused.
	if err := checkWork(l, event.KindPostClose, "bot", "s-cove", "cove", "r", OutcomeResolved, "", "", "", moveGate{}); err == nil {
		t.Error("another session of the holder's identity closed the claimed request")
	}
}

// N1: a cache folded by the rules before ByPt (version 13) is not used.
func TestAWorkCacheOfTheOldRulesIsFoldedAgain(t *testing.T) {
	env := Env{DataDir: t.TempDir()}
	l := newWorkLog()
	l.Apply(event.Event{ID: "r", Kind: event.KindPostRequest, Identity: "person", SessionID: "s-req", Participant: "lead", Content: []byte(`{"text":"Fix login"}`)}, 0)
	l.Next = 1
	l.Version = 13
	saveWorkCache(env, "conv", l)
	if _, why := loadWorkCacheWhy(env, "conv"); why != reindexOldRules {
		t.Errorf("a cache of version 13 was used (%q); the fold needs by_participant", why)
	}
}

// N5 and Q5: a live session that typed the name with other letters uses
// the roster's name, in the list and in the check.
func TestALiveNameWithOtherLettersIsUsed(t *testing.T) {
	a, _, _ := rosterWorld(t)
	rvAgentHost(t)
	if err := SaveRoster(Roster{Version: rosterVersion, Participants: map[string]RosterEntry{"Plumb": {Identities: []string{"a"}}, "cove": {Identities: []string{"a"}}}}); err != nil {
		t.Fatal(err)
	}

	runningSessions = func() []RunningSession { return []RunningSession{{ID: "other", Program: "claude", Handle: "PLUMB"}} }
	r, _, _ := LoadRoster()
	if use := RosterUse(r); use["Plumb"] != "claude other" || use["cove"] != "" {
		t.Errorf("the list: %v; want Plumb used by claude other, cove free", use)
	}

	if _, err := ChooseParticipant(a, "plumb"); err == nil || !strings.Contains(err.Error(), "live session other") {
		t.Errorf("plumb, while a live session is PLUMB: %v", err)
	}
}

// N3 without the review's world: a session pin is a name in the profile's
// identity folder, whatever the working directory holds.
func TestASessionPinIsReadInTheIdentityFolder(t *testing.T) {
	a, _, project := rosterWorld(t)
	if err := os.Mkdir(filepath.Join(project, "default"), 0o755); err != nil {
		t.Fatal(err)
	}

	id, err := resolveSessionPin(a.Profile, "default")
	if err != nil || absPath(id.Path) != absPath(a.Profile.Paths.DefaultIdentity) {
		t.Errorf("default with a folder default here: %+v %v", id, err)
	}
}
