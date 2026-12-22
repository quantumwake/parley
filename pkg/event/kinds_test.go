package event

import (
	"errors"
	"testing"
)

func claimRow() Event {
	return Event{ID: NewID(), Kind: KindPostClaim, Source: "claude-code", TSMs: 1, Identity: "bot", Content: []byte(`{"text":"mine"}`)}
}

// A client without the work extension refuses to write a work post: the
// kind is unknown to it, so nothing is written unchecked.
func TestAWriteOfAKindNobodyRegisteredIsRefused(t *testing.T) {
	if Known(KindPostClaim) {
		t.Fatal("post.claim is registered before the test registers it")
	}
	if err := claimRow().Validate(); !errors.Is(err, ErrUnknownKind) {
		t.Fatalf("an unregistered work kind: %v, want ErrUnknownKind", err)
	}

	if err := RegisterKinds(KindRule{Kind: KindPostClaim}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ForgetKinds(KindPostClaim) })

	if err := claimRow().Validate(); err != nil {
		t.Fatalf("once registered: %v", err)
	}
}

// The same client reads such a row: it decodes, it is a post, and its kind
// is kept as written, to be shown as a kind the reader does not know.
func TestAReadTakesAnyKind(t *testing.T) {
	if Known(KindPostClaim) {
		t.Fatal("post.claim is registered before the test")
	}
	for _, kind := range []string{"post.claim", "post.vote"} {
		e, err := FromRecord(map[string]any{"event_id": NewID(), "kind": kind, "source": "claude-code", "ts_ms": 1, "content": `{"text":"x"}`})
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}

		if string(e.Kind) != kind || !e.IsPost() {
			t.Fatalf("%s read as kind %q, post %v", kind, e.Kind, e.IsPost())
		}
	}
}

// An extension cannot change a core kind, and one kind cannot have two
// rules; a refused registration registers nothing.
func TestARegistrationThatConflictsRegistersNothing(t *testing.T) {
	t.Cleanup(func() { ForgetKinds("post.vote") })
	if err := RegisterKinds(KindRule{Kind: "post.vote"}, KindRule{Kind: KindPostAnswer}); !errors.Is(err, ErrBaseKind) {
		t.Fatalf("a base kind: %v, want ErrBaseKind", err)
	}

	if Known("post.vote") {
		t.Fatal("post.vote was registered by a refused call")
	}

	if err := RegisterKinds(KindRule{Kind: "post.vote"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ForgetKinds("post.vote") })

	if err := RegisterKinds(KindRule{Kind: "post.vote"}); err != nil {
		t.Fatalf("the same rule again: %v", err)
	}

	if err := RegisterKinds(KindRule{Kind: "post.vote", RequiresParent: true}); err == nil {
		t.Fatal("a second rule for one kind was accepted")
	}
}

// A registered kind that answers another row needs its parent, as a base
// answer does.
func TestARegisteredKindNeedsItsParent(t *testing.T) {
	if err := RegisterKinds(KindRule{Kind: KindPostMove, RequiresParent: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ForgetKinds(KindPostMove) })

	e := claimRow()
	e.Kind = KindPostMove
	if err := e.Validate(); !errors.Is(err, ErrMissingParent) {
		t.Fatalf("a move with no parent: %v, want ErrMissingParent", err)
	}

	e.ParentID = NewID()
	if err := e.Validate(); err != nil {
		t.Fatalf("a move with its parent: %v", err)
	}
}

// Two rules for one kind in the same call are refused as well, and the call
// registers none of its kinds.
func TestTwoRulesForOneKindInOneCallAreRefused(t *testing.T) {
	err := RegisterKinds(KindRule{Kind: "post.poll"}, KindRule{Kind: "post.vote"}, KindRule{Kind: "post.poll", RequiresParent: true})
	if err == nil {
		t.Fatal("two rules for post.poll in one call were accepted")
	}
	t.Cleanup(func() { ForgetKinds("post.poll", "post.vote") })

	if Known("post.poll") || Known("post.vote") {
		t.Fatal("a refused call registered some of its kinds")
	}

	if err := RegisterKinds(KindRule{Kind: "post.poll"}, KindRule{Kind: "post.poll"}); err != nil {
		t.Fatalf("the same rule twice in one call: %v", err)
	}
}
