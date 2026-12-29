package plugin

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// The hooks of a background agent record. A post that they showed it would pass
// the rules that say which post it gets.
func TestARecordOnlyHookShowsNoPost(t *testing.T) {
	a, b := gateEnv(t)
	post(t, a, "question", "is the move audited?", "")
	b.RecordOnly = true
	handleOnly := func(env Env, event string) {
		var out bytes.Buffer
		in := strings.NewReader(`{"hook_event_name":"` + event + `","prompt":"p","session_id":"` + b.Session + `"}`)
		if err := Handle(t.Context(), env, in, &out); err != nil {
			t.Fatal(err)
		}

		if got := strings.TrimSpace(out.String()); got != "{}" {
			t.Errorf("%s: %s", event, got)
		}
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		handleOnly(b, event)
	}

	refused := b
	refused.Refused = errors.New("this profile has a fault")
	handleOnly(refused, "SessionStart")

	// The session belongs to another profile than the one that the hook
	// resolved first: the hook takes that one up, and still only records.
	t.Setenv("STATEFS_AI_DATA", b.DataDir)
	t.Setenv("STATEFS_KEY_FILE", b.IdentityPath)
	moved := b
	moved.Profile.Name = "another"
	handleOnly(moved, "UserPromptSubmit")

	// It read no post, so none counts as seen.
	if text := Inject(t.Context(), b); !strings.Contains(text, "is the move audited?") {
		t.Errorf("the post is gone: %q", text)
	}
}
