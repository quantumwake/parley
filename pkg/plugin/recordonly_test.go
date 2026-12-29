package plugin

import (
	"bytes"
	"strings"
	"testing"
)

// The hooks of a background agent record. A post that they showed it would pass
// the rules that say which post it gets.
func TestARecordOnlyHookShowsNoPost(t *testing.T) {
	a, b := gateEnv(t)
	post(t, a, "question", "is the move audited?", "")
	b.RecordOnly = true
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		var out bytes.Buffer
		in := strings.NewReader(`{"hook_event_name":"` + event + `","prompt":"p","session_id":"` + b.Session + `"}`)
		if err := Handle(t.Context(), b, in, &out); err != nil {
			t.Fatal(err)
		}

		if got := strings.TrimSpace(out.String()); got != "{}" {
			t.Errorf("%s: %s", event, got)
		}
	}

	// It read no post, so none counts as seen.
	if text := Inject(t.Context(), b); !strings.Contains(text, "is the move audited?") {
		t.Errorf("the post is gone: %q", text)
	}
}
