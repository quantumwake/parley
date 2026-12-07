package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/agentaccess"
	"github.com/quantumwake/parley/pkg/event"
)

// gateCasesSHA256 is the hash of testdata/gatecases.json. statefs.ai's copy
// of the file is checked against the same value (design 08), so a change to
// the cases in one repo shows up as a hash change in the PR for the other.
const gateCasesSHA256 = "129369b69e646eb51d735f92d382f4d98716c62b3686554704da5fbf757646ef"

type gateCaseRow struct {
	Kind        string `json:"kind"`
	Identity    string `json:"identity"`
	Session     string `json:"session"`
	Participant string `json:"participant"`
	Stage       string `json:"stage"`
	Mark        string `json:"mark"`
	To          string `json:"to"`
	Evidence    string `json:"evidence"`
	// Unstamped is a row written before statefs stamps who wrote it (_by):
	// its identity is only what the client said.
	Unstamped bool `json:"unstamped"`
}

type gateCase struct {
	Name     string               `json:"name"`
	Workflow agentaccess.Workflow `json:"workflow"`
	Rows     []gateCaseRow        `json:"rows"`
	Move     gateCaseRow          `json:"move"`
	Want     string               `json:"want"`
}

// TestGateCases runs every shared gate case through parley's fold and
// gateRefusal: the same file statefs.ai's board fold is tested against.
func TestGateCases(t *testing.T) {
	b, err := os.ReadFile("testdata/gatecases.json")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if got := hex.EncodeToString(sum[:]); got != gateCasesSHA256 {
		t.Fatalf("testdata/gatecases.json changed (sha256 %s): update gateCasesSHA256 here and the same file and hash in statefs.ai", got)
	}

	var doc struct {
		Version int        `json:"version"`
		Cases   []gateCase `json:"cases"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Version != 1 || len(doc.Cases) == 0 {
		t.Fatalf("version %d, %d cases", doc.Version, len(doc.Cases))
	}

	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			l := newWorkLog()
			claim := ""
			for i, r := range c.Rows {
				e := gateCaseEvent(i, r, claim)
				if r.Kind == "claim" && claim == "" {
					claim = e.ID
				}
				l.apply(e, int64(i+1))
			}

			item := l.Items["row0"]
			if item == nil || item.State != WorkClaimed {
				t.Fatalf("the first row must post or claim the card, and a claim must hold it: %+v", item)
			}

			g := gateOf(c.Workflow, item.Stage)
			g.Evidence = c.Move.Evidence
			if got := gateReason(gateRefusal(item, g)); got != c.Want {
				t.Fatalf("leaving %s: %q, want %q (%s)", item.Stage, got, c.Want, gateRefusal(item, g))
			}
		})
	}
}

// gateCaseEvent is row i as the fold reads it. Row 0 is the card: a
// request, or an unprompted claim. A claim after a request replies to it;
// assessments and moves reply to the holding claim.
func gateCaseEvent(i int, r gateCaseRow, claim string) event.Event {
	// A row is stamped (_by) unless the case marks it unstamped, as before
	// statefs v0.5.39 ships the writer stamp.
	e := event.Event{ID: fmt.Sprintf("row%d", i), Identity: r.Identity, By: r.Identity, SessionID: r.Session, Participant: r.Participant}
	if r.Unstamped {
		e.By = ""
	}
	content := map[string]string{"text": r.Kind}
	switch r.Kind {
	case "request":
		e.Kind = event.KindPostRequest
	case "claim":
		e.Kind = event.KindPostClaim
		content["stage"] = r.Stage
		if i == 0 {
			content["subject"] = "the card"
		} else {
			e.ParentID = "row0"
		}
	case "assessment":
		e.Kind, e.ParentID = event.KindPostAssessment, claim
		content["mark"] = r.Mark
	case "move":
		e.Kind, e.ParentID = event.KindPostMove, claim
		content["stage"] = r.To
	}
	e.Content, _ = json.Marshal(content)
	return e
}

// gateReason is the case file's word for a refusal from gateRefusal.
func gateReason(why string) string {
	switch {
	case why == "":
		return ""
	case strings.Contains(why, "no independent pass"):
		return "no_pass"
	case strings.Contains(why, "names no approvers"):
		return "no_approvers_named"
	case strings.Contains(why, "no approver"):
		return "no_approver"
	case strings.Contains(why, "no evidence"):
		return "no_evidence"
	}
	return "unknown: " + why
}

// A poster stage counts the poster only when statefs stamped who wrote the
// card. An unstamped request is an identity anyone could write, so its
// poster approves nothing, as on the board until v0.5.39 (a review).
func TestAnUnstampedPosterApprovesNothing(t *testing.T) {
	l := newWorkLog()
	l.apply(event.Event{ID: "r1", Kind: event.KindPostRequest, Identity: "poster@example.com", SessionID: "s-post", Participant: "poster", Content: json.RawMessage(`{"text":"ship it"}`)}, 1)
	l.apply(event.Event{ID: "c1", Kind: event.KindPostClaim, ParentID: "r1", Identity: "builder@example.com", By: "builder@example.com", SessionID: "s-build", Participant: "builder", Content: json.RawMessage(`{"text":"mine","stage":"design"}`)}, 2)
	l.apply(event.Event{ID: "a1", Kind: event.KindPostAssessment, ParentID: "c1", Identity: "poster@example.com", By: "poster@example.com", SessionID: "s-post", Participant: "poster", Content: json.RawMessage(`{"mark":"verified","text":"ok"}`)}, 3)

	item := l.Items["r1"]
	if item == nil || item.ByStamped {
		t.Fatalf("an unstamped request: %+v", item)
	}
	why := gateRefusal(item, moveGate{Gate: gateApproval, Poster: true})
	if !strings.Contains(why, "only once statefs stamps who wrote it") {
		t.Fatalf("the unstamped poster's pass approves nothing: %q", why)
	}
}
