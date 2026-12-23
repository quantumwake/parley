package statefs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
)

// Append refuses a kind nobody registered before any network call: here a
// work kind, in a program that uses the store without the work extension,
// and a kind no extension has. The directory address is unreachable, so a
// call that went to the network would fail another way.
func TestAppendRefusesAnUnknownKindOffline(t *testing.T) {
	st := New(Config{Directory: "http://127.0.0.1:1"})
	for _, kind := range []event.Kind{event.KindPostClaim, "post.vote"} {
		e := event.Event{ID: event.NewID(), Kind: kind, Source: "claude-code", TSMs: 1, Identity: "bot", Content: []byte(`{"text":"x"}`)}
		_, err := st.Append(context.Background(), "ns", []event.Event{e}, true)
		if !errors.Is(err, store.ErrInvalidEvent) || !strings.Contains(err.Error(), "unknown kind") {
			t.Fatalf("%s: %v, want an invalid event for an unknown kind", kind, err)
		}
	}
}
