package work

import (
	"errors"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
)

func row(kind event.Kind, parent string) event.Event {
	return event.Event{ID: event.NewID(), Kind: kind, Source: "claude-code", TSMs: 1, Identity: "bot", ParentID: parent, Content: []byte(`{"text":"x"}`)}
}

// The work kinds, once registered: a close and a move need the claim or
// request they act on; the others stand alone.
func TestTheWorkKindsAndTheirParents(t *testing.T) {
	if err := Register(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, k := range Kinds {
			event.ForgetKinds(k.Kind)
		}
	})

	for _, c := range []struct {
		kind  event.Kind
		needs bool
	}{
		{event.KindPostRequest, false},
		{event.KindPostClaim, false},
		{event.KindPostClose, true},
		{event.KindPostMove, true},
		{event.KindPostObjective, false},
		{event.KindPostAssessment, false},
	} {
		err := row(c.kind, "").Validate()
		if c.needs && !errors.Is(err, event.ErrMissingParent) {
			t.Errorf("%s with no parent: %v, want ErrMissingParent", c.kind, err)
		}
		if !c.needs && err != nil {
			t.Errorf("%s with no parent: %v", c.kind, err)
		}
		if err := row(c.kind, event.NewID()).Validate(); err != nil {
			t.Errorf("%s with a parent: %v", c.kind, err)
		}
	}

	if len(Kinds) != 6 {
		t.Fatalf("the work extension registers %d kinds, want 6", len(Kinds))
	}
}

// Register can run again: a second call with the same rules changes nothing.
func TestRegisterTwiceIsAllowed(t *testing.T) {
	t.Cleanup(func() {
		for _, k := range Kinds {
			event.ForgetKinds(k.Kind)
		}
	})
	if err := Register(); err != nil {
		t.Fatal(err)
	}
	if err := Register(); err != nil {
		t.Fatalf("a second Register: %v", err)
	}
}
