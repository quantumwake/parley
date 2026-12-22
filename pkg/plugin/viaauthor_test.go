package plugin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
)

// The names the author matrix uses: the holder of a claim, an approver,
// another member, and an agent identity.
const (
	mxHolder   = "acct-holder-1a2b"
	mxApprover = "acct-approver-3c4d"
	mxOther    = "acct-other-5e6f"
	mxAgent    = "agent-mac"
)

// mxRow is one row's author fields: who the client says wrote it, the
// member's stamp, and the via the client wrote.
type mxRow struct {
	name     string
	identity string
	by       string
	via      *event.Via
}

func mxVia(agent string) *event.Via {
	return &event.Via{Host: "claude-code", Session: "0f1e2d3c-agent-session", Agent: agent}
}

func mxContent(m map[string]any) json.RawMessage {
	b, _ := json.Marshal(m)
	return b
}

// mxRows is every author a row can carry: stamped or not, with a via or
// not, and the via naming the same identity as the stamp or another one.
func mxRows(same string) []mxRow {
	return []mxRow{
		{"unstamped, no via, same name", same, "", nil},
		{"unstamped, no via, another name", mxOther, "", nil},
		{"stamped, no via, same name", same, same, nil},
		{"stamped another, no via, identity says the same name", same, mxOther, nil},
		{"stamped, via names the same name", mxOther, mxOther, mxVia(same)},
		{"stamped, via names another name", mxOther, mxOther, mxVia(mxAgent)},
		{"stamped as the same name, via an agent", same, same, mxVia(mxAgent)},
		{"stamped, via with no agent", mxOther, mxOther, mxVia("")},
		{"unstamped, via names the same name", mxOther, "", mxVia(same)},
		{"unstamped, via names another name", same, "", mxVia(mxAgent)},
	}
}

// The holder check: who may close a claim that a stamped holder made.
// Only a row that is the holder's may close it. A row with no stamp is the
// client's word in each of its fields, as before.
func TestTheAuthorMatrixForTheHolderCheck(t *testing.T) {
	want := map[string]bool{
		"unstamped, no via, same name":                         true,
		"unstamped, no via, another name":                      false,
		"stamped, no via, same name":                           true,
		"stamped another, no via, identity says the same name": false,
		"stamped, via names the same name":                     false,
		"stamped, via names another name":                      false,
		"stamped as the same name, via an agent":               false,
		"stamped, via with no agent":                           false,
		"unstamped, via names the same name":                   true,
		"unstamped, via names another name":                    false,
	}

	for _, r := range mxRows(mxHolder) {
		t.Run(r.name, func(t *testing.T) {
			l := newWorkLog()
			req := event.Event{ID: "01JREQ0000000000000000000A", Kind: event.KindPostRequest, Identity: mxApprover, By: mxApprover, Content: mxContent(map[string]any{"text": "ship it"})}
			claim := event.Event{ID: "01JCLM0000000000000000000A", Kind: event.KindPostClaim, Identity: mxHolder, By: mxHolder, ParentID: req.ID, ReplyTo: req.ID, Content: mxContent(map[string]any{"text": "mine"})}
			closeRow := event.Event{ID: "01JCLS0000000000000000000A", Kind: event.KindPostClose, Identity: r.identity, By: r.by, Via: r.via, ParentID: claim.ID, ReplyTo: claim.ID, Content: mxContent(map[string]any{"text": "done", "outcome": OutcomeResolved})}
			for i, e := range []event.Event{req, claim, closeRow} {
				l.apply(e, int64(i+1))
			}

			closed := l.Items[req.ID].State == WorkClosed
			if closed != want[r.name] {
				t.Fatalf("closed %v, want %v (effect %q, counts as %q)", closed, want[r.name], l.Effects[closeRow.ID], postedBy(closeRow))
			}

			// The check before a write names the author the fold does.
			// The member stamps a via row with the credential's username,
			// which is the row's identity; other rows are written as is.
			if r.via != nil && r.by == r.identity {
				written := writtenAs(event.Event{Identity: r.identity, Via: r.via})
				if postedBy(written) != postedBy(closeRow) {
					t.Fatalf("before the write %q, after %q", postedBy(written), postedBy(closeRow))
				}
			}
		})
	}
}

// The gate pass: which assessment opens a stage that needs one approver.
// The same rows, and the same answers, as the holder check.
func TestTheAuthorMatrixForTheGatePass(t *testing.T) {
	want := map[string]bool{
		"unstamped, no via, same name":                         true,
		"unstamped, no via, another name":                      false,
		"stamped, no via, same name":                           true,
		"stamped another, no via, identity says the same name": false,
		"stamped, via names the same name":                     false,
		"stamped, via names another name":                      false,
		"stamped as the same name, via an agent":               false,
		"stamped, via with no agent":                           false,
		"unstamped, via names the same name":                   true,
		"unstamped, via names another name":                    false,
	}

	gate := moveGate{Gate: gateApproval, Approvers: []string{mxApprover}}
	for _, r := range mxRows(mxApprover) {
		t.Run(r.name, func(t *testing.T) {
			l := newWorkLog()
			req := event.Event{ID: "01JREQ0000000000000000000B", Kind: event.KindPostRequest, Identity: mxOther, By: mxOther, Content: mxContent(map[string]any{"text": "ship it", "stage": "review"})}
			claim := event.Event{ID: "01JCLM0000000000000000000B", Kind: event.KindPostClaim, Identity: mxHolder, By: mxHolder, SessionID: "holder", ParentID: req.ID, ReplyTo: req.ID, Content: mxContent(map[string]any{"text": "mine"})}
			pass := event.Event{ID: "01JPAS0000000000000000000B", Kind: event.KindPostAssessment, Identity: r.identity, By: r.by, Via: r.via, SessionID: "approver", ParentID: claim.ID, ReplyTo: claim.ID, Content: mxContent(map[string]any{"mark": "verified"})}
			for i, e := range []event.Event{req, claim, pass} {
				l.apply(e, int64(i+1))
			}

			why := gateRefusal(l.Items[req.ID], gate)
			if opened := why == ""; opened != want[r.name] {
				t.Fatalf("opened %v, want %v (%q; counts as %q)", opened, want[r.name], why, passAuthor(l.Items[req.ID].Passes[0]))
			}
		})
	}
}

// An agent that writes through a person's credential keeps the claims it
// makes that way: its claim and its close get the same name. The person,
// and the agent under its own identity, are someone else.
func TestAnAgentWritingThroughAPersonKeepsItsOwnClaim(t *testing.T) {
	cases := []struct {
		name  string
		close event.Event
		want  bool
	}{
		{"the same agent through the same person", event.Event{Identity: mxHolder, By: mxHolder, Via: mxVia(mxAgent)}, true},
		{"the person", event.Event{Identity: mxHolder, By: mxHolder}, false},
		{"the agent as itself", event.Event{Identity: mxAgent, By: mxAgent}, false},
		{"the same agent through another person", event.Event{Identity: mxOther, By: mxOther, Via: mxVia(mxAgent)}, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newWorkLog()
			claim := event.Event{ID: "01JCLM0000000000000000000C", Kind: event.KindPostClaim, Identity: mxHolder, By: mxHolder, Via: mxVia(mxAgent), Content: mxContent(map[string]any{"text": "mine", "subject": "pkg/x"})}
			l.apply(claim, 1)

			e := c.close
			e.ID, e.Kind, e.ParentID, e.ReplyTo = "01JCLS0000000000000000000C", event.KindPostClose, claim.ID, claim.ID
			e.Content = mxContent(map[string]any{"text": "done", "outcome": OutcomeResolved})
			l.apply(e, 2)

			if closed := l.Items[claim.ID].State == WorkClosed; closed != c.want {
				t.Fatalf("closed %v, want %v (%q)", closed, c.want, l.Effects[e.ID])
			}
		})
	}
}

// viaAuthor and its callers, value by value.
func TestViaAuthorNames(t *testing.T) {
	cases := []struct {
		name string
		via  *event.Via
		by   string
		want string
	}{
		{"no via", nil, "", ""},
		{"no via, stamped", nil, mxHolder, ""},
		{"no host", &event.Via{Session: "s", Agent: mxAgent}, mxHolder, ""},
		{"a blank host", &event.Via{Host: "  ", Agent: mxAgent}, "", ""},
		{"an agent, no stamp", mxVia(mxAgent), "", mxAgent},
		{"an agent, stamped", mxVia(mxAgent), mxHolder, "via:" + mxHolder + ":" + mxAgent},
		{"spaces are trimmed", &event.Via{Host: "claude-code", Session: "s", Agent: " " + mxAgent + " "}, " " + mxHolder + " ", "via:" + mxHolder + ":" + mxAgent},
		{"no agent, no stamp", &event.Via{Host: "codex", Session: "s1"}, "", "via:codex:s1"},
		{"no agent, stamped", &event.Via{Host: "codex", Session: "s1"}, mxHolder, "via:" + mxHolder + ":via:codex:s1"},
	}

	for _, c := range cases {
		if got := viaAuthor(c.via, c.by); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}

	if got := passAuthor(WorkPass{Identity: mxOther, Via: "via:x:y"}); got != "via:x:y" {
		t.Errorf("a pass keeps its via name: %q", got)
	}
	if got := passAuthor(WorkPass{Identity: mxOther, By: mxApprover}); got != mxApprover {
		t.Errorf("a stamped pass is its stamp: %q", got)
	}
	if got := passAuthor(WorkPass{Identity: mxApprover}); got != mxApprover {
		t.Errorf("an unstamped pass is its identity: %q", got)
	}

	// A stamp on the post before the write is not read: the member stamps
	// the credential's username. A row with no via is its identity.
	if got := writtenAs(event.Event{Identity: mxHolder, By: mxOther, Via: mxVia(mxAgent)}); got.By != mxHolder {
		t.Errorf("a via row is stamped with its credential: %q", got.By)
	}
	if got := postedBy(writtenAs(event.Event{Identity: mxHolder, By: mxOther})); got != mxHolder {
		t.Errorf("a row with no via is its identity before the write: %q", got)
	}
	if !strings.HasPrefix(postedBy(writtenAs(event.Event{Identity: mxHolder, Via: mxVia(mxAgent)})), "via:"+mxHolder+":") {
		t.Errorf("a via row before the write does not name its credential")
	}
}
