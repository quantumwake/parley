package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
)

var updateWorkGolden = flag.Bool("update-work-golden", false, "rewrite testdata/work-golden.txt from the current output of parley work")

func withEvidence(ev string) PostOption {
	return WithLodestar("", "", "", "", "", "", "", ev, "", "", "", "", "", "")
}

// goldenBoard is one channel with every state parley work shows: open,
// claimed, staged and moved, passed, closed (resolved and shipped),
// handed over, closed for its holder by an admin, a close for the holder
// that was refused, and a claim written through an agent session. Rows
// carry the member's stamp, as they do in production.
func goldenBoard(t *testing.T) (a, o Env) {
	t.Helper()
	ctx := context.Background()
	a, b, o := workSessions(t)
	memberStamp = authorOf
	t.Cleanup(func() { memberStamp = nil })
	stubAdmins(t, []string{"other"}, true)

	r1, _ := post(t, a, "request", "members join", "", WithStage("build", "studio"), withObjective("obj1"), WithInitiative("", "", "", []string{"team=web"}))
	post(t, b, "claim", "mine", r1)
	post(t, a, "request", "tidy tabs", "")

	c2, _ := post(t, o, "claim", "split the board", "", WithSubject("pkg/work"), WithStage("build", "studio"), withObjective("obj2"))
	post(t, o, "move", "ready for review", c2, WithStage("review", "studio"), withEvidence("tests pass"))
	post(t, a, "assessment", "looks right", c2, WithLodestar("", "", "", "", "", "obj2", "", "the suite", "verified", "measured", "load", "ci", "anyone", "agent"))

	r3, _ := post(t, a, "request", "old bug", "")
	c3, _ := post(t, b, "claim", "on it", r3)
	post(t, b, "close", "fixed", c3, WithOutcome(OutcomeResolved), WithInitiative("v0.11.0", "", "", nil))

	r4, _ := post(t, a, "request", "hand this on", "")
	c4, _ := post(t, b, "claim", "for now", r4)
	post(t, b, "close", "someone else", c4, WithOutcome(OutcomeHandedOver))

	c5, _ := post(t, a, "claim", "stuck task", "", WithSubject("ops/backup"))
	post(t, o, "close", "the holder left", c5, WithOutcome(OutcomeResolved), WithFor("agent"), withEvidence("the session ended on 12-20"))

	// Two rows no parley Post writes as they stand: a close for the holder
	// by someone who is not an admin (the check before a write refuses it;
	// the fold refuses it too and says why), and a claim an agent session
	// wrote through the person "other".
	st, _ := StoreFromEnv(a)
	cid, _ := resolveShared(ctx, a, st, "issues")
	c6, _ := post(t, o, "claim", "rotate keys", "", WithSubject("ops/keys"))
	raw := func(ago time.Duration, e event.Event) {
		t.Helper()
		e.ID, e.TSMs, e.Source = event.NewID(), time.Now().Add(-ago).UnixMilli(), "claude-code"
		if _, err := conversation.Attach(st, cid).Append(ctx, true, e); err != nil {
			t.Fatal(err)
		}
	}
	body := func(m map[string]any) json.RawMessage { b, _ := json.Marshal(m); return b }
	raw(3*time.Hour, event.Event{Kind: event.KindPostClose, Identity: "agent", By: "agent", SessionID: a.Session, ParentID: c6,
		Content: body(map[string]any{"text": "not yours", "outcome": "resolved", "for": "other", "evidence": "I asked"})})
	raw(10*24*time.Hour, event.Event{Kind: event.KindPostClaim, Identity: "other", By: "other", SessionID: "dddddddd-4444",
		Via:     &event.Via{Host: "claude-code", Session: "eeeeeeee-5555", Agent: "helper"},
		Content: body(map[string]any{"text": "via an agent", "subject": "docs/guide"})})

	return a, o
}

// The output of parley work for one board, as it is before the work
// extension moves onto the extension host (R86 2b). The switch to RunVerb
// must leave every byte of it the same.
func TestParleyWorkOutputIsTheGolden(t *testing.T) {
	a, o := goldenBoard(t)

	var got bytes.Buffer
	for _, run := range []struct {
		who string
		env Env
		f   WorkFilter
	}{
		{"a", a, WorkFilter{}},
		{"a", a, WorkFilter{All: true}},
		{"o", o, WorkFilter{All: true}},
		{"a", a, WorkFilter{Stage: "review"}},
		{"a", a, WorkFilter{Objective: "obj1"}},
		{"a", a, WorkFilter{Objective: NoObjective}},
		{"a", a, WorkFilter{Label: "team=web"}},
		{"a", a, WorkFilter{Stage: "nowhere"}},
	} {
		fmt.Fprintf(&got, "== %s %+v\n", run.who, run.f)
		if err := ListWork(context.Background(), run.env, nil, run.f, &got); err != nil {
			t.Fatal(err)
		}
	}

	path := filepath.Join("testdata", "work-golden.txt")
	if *updateWorkGolden {
		if err := os.WriteFile(path, got.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("parley work output changed:\n--- want\n%s\n--- got\n%s", want, got.Bytes())
	}
}
