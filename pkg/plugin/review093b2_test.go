package plugin

import (
	"testing"

	"github.com/quantumwake/parley/pkg/event"
)

// The requester's identity (not the holder's), in another named session than the one that wrote the request.
func TestRVB_RequesterIdentityInAnotherSession(t *testing.T) {
	l := newWorkLog()
	l.Apply(event.Event{ID: "r", Kind: event.KindPostRequest, Identity: "owner", SessionID: "s-a", Participant: "lodestar", Content: []byte(`{"text":"Fix login"}`)}, 0)
	l.Apply(event.Event{ID: "c", Kind: event.KindPostClaim, Identity: "bot", SessionID: "s-plumb", Participant: "plumb", ParentID: "r", Content: []byte(`{"text":"mine"}`)}, 1)
	for _, o := range []string{OutcomeResolved, OutcomeDropped} {
		err := checkWork(l, event.KindPostClose, "owner", "s-b", "champion", "r", o, "", "", "", moveGate{})
		t.Logf("owner in session s-b as champion closes its own request (%s): %v", o, err)
	}
}
