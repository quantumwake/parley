package plugin

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/conversation"
)

func contentOf(t *testing.T, env Env, id string) string {
	t.Helper()
	for e, err := range conversation.Attach(mustStore(t, env), mustID(t, env, "issues")).Scan(context.Background(), 0, 0) {
		if err == nil && e.ID == id {
			return string(e.Content)
		}
	}
	t.Fatalf("no post %s", id)
	return ""
}

// Each field is stored on the kind it belongs to, and parley work shows it.
func TestTheInitiativeFieldsAreStoredAndShown(t *testing.T) {
	a, b, _ := workSessions(t)
	req, _ := post(t, a, "request", "members join on sign-in", "", WithInitiative("", "rowan", "", []string{"project=studio", "sprint=2026-w41", "project=studio"}))
	if c := contentOf(t, a, req); !strings.Contains(c, `"decide":"rowan"`) || !strings.Contains(c, `"labels":["project=studio","sprint=2026-w41"]`) {
		t.Fatalf("request content: %s", c)
	}
	if got := workList(t, a, WorkFilter{}); !strings.Contains(got, "decide: rowan") || !strings.Contains(got, "project=studio") {
		t.Fatalf("listed: %s", got)
	}

	claim, _ := post(t, b, "claim", "mine", req)
	post(t, b, "close", "done", claim, WithOutcome(OutcomeResolved), WithInitiative("https://github.com/example/app/pull/267", "", "", nil))
	got := workList(t, a, WorkFilter{All: true})
	if !strings.Contains(got, "shipped in https://github.com/example/app/pull/267") || strings.Contains(got, "decide: rowan") {
		t.Fatalf("a resolved close shows what it shipped in, and a closed item no longer waits on a decision: %s", got)
	}

	q, _ := post(t, a, "question", "resize production Postgres?", "", WithInitiative("", "rowan", "", nil))
	if c := contentOf(t, a, q); !strings.Contains(c, `"decide":"rowan"`) {
		t.Fatalf("question content: %s", c)
	}

	parent, _ := post(t, a, "objective", "", "", WithLodestar("Studio revamp", "every screen live", "rowan", "", "", "", "", "", "", "", "", "", "", ""))
	epic, _ := post(t, a, "objective", "", "", WithLodestar("Templates", "templates screen live", "rowan", "", "", "", "", "", "", "", "", "", "", ""), WithInitiative("", "", parent, []string{"project=studio"}))
	if c := contentOf(t, a, epic); !strings.Contains(c, `"part_of":"`+parent+`"`) || !strings.Contains(c, `"labels":["project=studio"]`) || !strings.Contains(c, `"goal":"Templates"`) {
		t.Fatalf("objective content: %s", c)
	}
}

// Each field is refused on the wrong kind, with what to do instead, and
// bad values are refused rather than stored.
func TestTheInitiativeFieldsAreRefusedWhereTheyDoNotBelong(t *testing.T) {
	a, b, _ := workSessions(t)
	req, _ := post(t, a, "request", "x", "")
	claim, _ := post(t, b, "claim", "mine", req)
	for _, tc := range []struct {
		kind, replyTo string
		opts          []PostOption
		want          string
	}{
		{"comment", "", []PostOption{WithInitiative("v1", "", "", nil)}, "shipped_in goes on a close with outcome resolved"},
		{"close", claim, []PostOption{WithOutcome(OutcomeDropped), WithInitiative("v1", "", "", nil)}, "shipped_in goes on a close with outcome resolved"},
		{"claim", req, []PostOption{WithInitiative("", "rowan", "", nil)}, "decide goes on a request or a question"},
		{"request", "", []PostOption{WithInitiative("", "", "01M43A7YYCRKAX31N9CA676JTD", nil)}, "part_of goes on an objective"},
		{"comment", "", []PostOption{WithInitiative("", "", "", []string{"project=studio"})}, "a label goes on a request or an objective"},
		{"request", "", []PostOption{WithInitiative("", "", "", []string{"Project=studio"})}, "a label is key=value"},
		{"request", "", []PostOption{WithInitiative("", "", "", []string{"project="})}, "a label is key=value"},
		{"request", "", []PostOption{WithInitiative("", "", "", []string{"nokey"})}, "a label is key=value"},
		{"request", "", []PostOption{WithInitiative("", "", "", []string{"project=" + strings.Repeat("x", maxLabelVal+1)})}, "at most"},
		{"request", "", []PostOption{WithInitiative("", "line one\nline two", "", nil)}, "one line of plain text"},
		{"request", "", []PostOption{WithInitiative("", "Rowan Ellery", "", nil)}, "decide names an identity or a handle"},
		{"request", "", []PostOption{WithInitiative("", strings.Repeat("k", maxDecide+1), "", nil)}, "at most"},
	} {
		var out bytes.Buffer
		err := Post(context.Background(), b, "issues", tc.kind, "x", "", tc.replyTo, nil, &out, tc.opts...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v (want %q)", tc.kind, err, tc.want)
		}
	}

	if err := Post(context.Background(), a, "issues", "objective", "", "", "", nil, &bytes.Buffer{}, WithLodestar("g", "d", "o", "", "", "", "", "", "", "", "", "", "", ""), WithInitiative("", "", "studio-revamp", nil)); err == nil || !strings.Contains(err.Error(), "part_of is an objective's event id") {
		t.Fatalf("part_of must be an event id: %v", err)
	}

	var many []string
	for i := 0; i <= maxLabels; i++ {
		many = append(many, "k"+string(rune('a'+i))+"=v")
	}
	var out bytes.Buffer
	if err := Post(context.Background(), a, "issues", "request", "x", "", "", nil, &out, WithInitiative("", "", "", many)); err == nil || !strings.Contains(err.Error(), "at most 10 labels") {
		t.Fatalf("too many labels: %v", err)
	}
}

// parley work filters by one label.
func TestParleyWorkFiltersByLabel(t *testing.T) {
	a, _, _ := workSessions(t)
	post(t, a, "request", "members join", "", WithInitiative("", "", "", []string{"project=studio"}))
	post(t, a, "request", "cloud move", "", WithInitiative("", "", "", []string{"project=cloud"}))
	post(t, a, "request", "no label", "")
	got := workList(t, a, WorkFilter{Label: "project = studio"})
	if !strings.Contains(got, "members join") || strings.Contains(got, "cloud move") || strings.Contains(got, "no label") {
		t.Fatalf("--label project=studio: %s", got)
	}
}

// decide takes an identity or a handle, as --to does, so the page can
// match it to a viewer; a leading @ is dropped.
func TestDecideNamesAnIdentityOrAHandle(t *testing.T) {
	a, _, _ := workSessions(t)
	for in, want := range map[string]string{"ana@example.com": "ana@example.com", "@reviewer": "reviewer", "agent-a1b2c3d4": "agent-a1b2c3d4"} {
		id, _ := post(t, a, "request", "x", "", WithInitiative("", in, "", nil))
		if c := contentOf(t, a, id); !strings.Contains(c, `"decide":"`+want+`"`) {
			t.Fatalf("%q: %s", in, c)
		}
	}
}
