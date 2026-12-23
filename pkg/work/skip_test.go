package work

import (
	"slices"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
)

func skipRow(t *testing.T, l *WorkLog, pos int64, id, kind, by, parent string, content map[string]any) {
	t.Helper()
	e, err := event.FromRecord(map[string]any{"event_id": id, "kind": "post." + kind, "identity": by, "_by": by, "session_id": "s-" + by, "participant": by, "reply_to": parent, "content": content})
	if err != nil {
		t.Fatal(err)
	}
	l.Apply(e, pos)
}

// A row that will not decode may have ended a claim or moved a card. So no
// one claims, moves or closes a card that is older than it; a card after it
// is not affected.
func TestACardOlderThanASkippedRowIsNotChanged(t *testing.T) {
	l := NewWorkLog()
	l.AdminLookup = func() ([]string, bool) { return []string{"carol"}, true }
	skipRow(t, l, 1, "R1", "request", "rita", "", map[string]any{"text": "held"})
	skipRow(t, l, 2, "C1", "claim", "alice", "R1", map[string]any{"text": "mine", "stage": "build"})
	skipRow(t, l, 3, "R2", "request", "rita", "", map[string]any{"text": "open"})
	checks := map[string]func(request, claim string) error{
		"claim": func(request, _ string) error {
			return CheckWork(l, event.KindPostClaim, "bob", "s-bob", "bob", request, "", "", "", "", MoveGate{})
		},
		"move": func(_, claim string) error {
			return CheckWork(l, event.KindPostMove, "alice", "s-alice", "alice", claim, "", "", "review", "", MoveGate{})
		},
		"close": func(_, claim string) error {
			return CheckWork(l, event.KindPostClose, "alice", "s-alice", "alice", claim, OutcomeResolved, "", "", "", MoveGate{})
		},
		"withdrawal": func(request, _ string) error {
			return CheckWork(l, event.KindPostClose, "rita", "s-rita", "rita", request, OutcomeDropped, "", "", "", MoveGate{})
		},
		"close for the holder": func(_, claim string) error {
			return CheckCloseFor(l, event.Event{ID: "F", Kind: event.KindPostClose, Identity: "carol", Content: []byte(`{"outcome":"resolved","for":"alice","evidence":"PR 1"}`)}, claim, OutcomeResolved)
		},
	}
	for name, check := range checks {
		if err := check("R2", "C1"); err != nil {
			t.Errorf("%s, no row skipped: %v", name, err)
		}
	}

	l.Skip("", 4)
	for name, check := range checks {
		if err := check("R2", "C1"); err == nil || !strings.Contains(err.Error(), "the row at @4, after this card, cannot be read") {
			t.Errorf("%s of a card before the skipped row: %v", name, err)
		}
	}

	skipRow(t, l, 5, "R3", "request", "rita", "", map[string]any{"text": "held"})
	skipRow(t, l, 6, "C3", "claim", "alice", "R3", map[string]any{"text": "mine", "stage": "build"})
	skipRow(t, l, 7, "R4", "request", "rita", "", map[string]any{"text": "open"})
	for name, check := range checks {
		if err := check("R4", "C3"); err != nil {
			t.Errorf("%s of a card after the skipped row: %v", name, err)
		}
	}

	if err := CheckWork(l, event.KindPostClaim, "bob", "s-bob", "bob", "", "", "a new subject", "", "", MoveGate{}); err != nil {
		t.Errorf("work that nobody requested: %v", err)
	}
}

// The first row with an id is the post, also when it will not decode.
func TestASkippedRowKeepsItsID(t *testing.T) {
	l := NewWorkLog()
	skipRow(t, l, 1, "R", "request", "rita", "", map[string]any{"text": "do it"})
	l.Skip("C", 2)
	l.Skip("R", 3)
	skipRow(t, l, 4, "C", "claim", "bob", "R", map[string]any{"text": "a repeat"})
	if item := l.Items["R"]; item.State != WorkOpen || l.Authors["R"].Pos != 1 || !slices.Equal(l.Unread, []int64{2, 3}) {
		t.Errorf("R is %s by %q, its row is %d, skipped %v", item.State, item.HoldID, l.Authors["R"].Pos, l.Unread)
	}
}

// A row whose via names nobody is not the person's own: it does not end the
// person's claim and does not pass as an approver.
func TestAViaThatNamesNobodyIsNotThePerson(t *testing.T) {
	e, err := event.FromRecord(map[string]any{"event_id": "E", "kind": "post.close", "identity": "alice", "_by": "alice", "via": map[string]any{"host": "codex", "agent": 5}})
	if err != nil {
		t.Fatal(err)
	}

	if got := PostedBy(e); got != "via:alice:via:?:" {
		t.Errorf("counts as %q", got)
	}
}

// A board in the cache was folded with the rules of its version. When a
// change here or in event.FromRecord makes one row mean something else,
// raise WorkFoldVersion and this number, or old boards stay as they were.
func TestTheFoldVersionIsTheOneOfTheseRules(t *testing.T) {
	if WorkFoldVersion != 20 {
		t.Errorf("WorkFoldVersion is %d: say here which rule changed", WorkFoldVersion)
	}
}
