package conversation

import (
	"context"
	"errors"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
)

// The writer refuses a kind nobody registered when it is added, before it
// is buffered: a work kind in a program without the work extension, and a
// kind no extension has.
func TestTheWriterRefusesAnUnknownKind(t *testing.T) {
	w := NewWriter(Attach(store.NewFake(), "ns"), 16)
	for _, kind := range []event.Kind{event.KindPostClaim, "post.vote"} {
		e := event.Event{ID: event.NewID(), Kind: kind, Source: "claude-code", TSMs: 1, Identity: "bot", Content: []byte(`{"text":"x"}`)}
		if err := w.Add(context.Background(), e); !errors.Is(err, event.ErrUnknownKind) {
			t.Fatalf("%s: %v, want ErrUnknownKind", kind, err)
		}
	}
}
