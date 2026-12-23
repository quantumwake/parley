package plugin

import (
	"bytes"
	"context"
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
				l.Apply(e, int64(i+1))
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
				l.Apply(e, int64(i+1))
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
			l.Apply(claim, 1)

			e := c.close
			e.ID, e.Kind, e.ParentID, e.ReplyTo = "01JCLS0000000000000000000C", event.KindPostClose, claim.ID, claim.ID
			e.Content = mxContent(map[string]any{"text": "done", "outcome": OutcomeResolved})
			l.Apply(e, 2)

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

// An agent session that claims through a person closes and moves its own
// claim on a store that stamps and on one that does not. The writer cannot
// tell which it writes to; the check before the write lets it through when
// either name the fold may give passes. (review of #43, finding 1)
func TestAnAgentThroughAPersonClosesAndMovesItsOwnClaimOnEitherStore(t *testing.T) {
	for _, stamps := range []bool{false, true} {
		for _, kind := range []string{"close", "move"} {
			name := map[bool]string{false: "a store that does not stamp", true: "a store that stamps"}[stamps] + ", " + kind
			t.Run(name, func(t *testing.T) {
				r := newGateRig(t)
				env := r.switched(t, rigPerson)
				if _, err := SetParticipant(env, "mac-agent"); err != nil {
					t.Fatal(err)
				}

				if stamps {
					memberStamp = func(env Env) string { return authorOf(env) }
					t.Cleanup(func() { memberStamp = nil })
				}

				SetActAs(ActAs{AsPerson: true})
				t.Cleanup(func() { SetActAs(ActAs{}) })
				var out bytes.Buffer
				if err := Post(context.Background(), env, "general", "claim", "mine", "", "", nil, &out, WithSubject("pkg/"+kind)); err != nil {
					t.Fatalf("claim: %v", err)
				}

				rows := r.rows(t)
				claim := rows[len(rows)-1]
				if claim.Via == nil || (claim.By != "") != stamps {
					t.Fatalf("want a via row, stamped %v: via=%+v by=%q", stamps, claim.Via, claim.By)
				}

				opt := WithOutcome(OutcomeResolved)
				if kind == "move" {
					opt = WithStage("build", "")
				}
				if err := Post(context.Background(), env, "general", kind, "next", "", claim.ID, nil, &out, opt); err != nil {
					t.Fatalf("the same agent through the same person could not %s its own claim: %v", kind, err)
				}
			})
		}
	}
}

// One credential is one participant, whatever name its rows count as: a
// row stamped X and a row stamped X with a via are not two identities. A
// pass between them is never "verified, another identity"; from another
// session under another handle it is attested. (review of #43, finding 2)
func TestOneCredentialIsOneParticipantWhateverItsVia(t *testing.T) {

	fold := func(claimBy string, claimVia, passVia, reqVia *event.Via, passBy, session, handle string) (*workLog, *WorkItem) {
		l := newWorkLog()
		req := event.Event{ID: "01JREQ0000000000000000000Z", Kind: event.KindPostRequest, Identity: claimBy, By: claimBy, Via: reqVia, Content: mxContent(map[string]any{"text": "ship it", "stage": "review"})}
		claim := event.Event{ID: "01JCLM0000000000000000000Z", Kind: event.KindPostClaim, Identity: claimBy, By: claimBy, Via: claimVia, SessionID: "s1", Participant: "p1", ParentID: req.ID, ReplyTo: req.ID, Content: mxContent(map[string]any{"text": "mine"})}
		pass := event.Event{ID: "01JPAS0000000000000000000Z", Kind: event.KindPostAssessment, Identity: passBy, By: passBy, Via: passVia, SessionID: session, Participant: handle, ParentID: claim.ID, ReplyTo: claim.ID, Content: mxContent(map[string]any{"mark": "verified"})}
		for i, e := range []event.Event{req, claim, pass} {
			l.Apply(e, int64(i+1))
		}
		return l, l.Items[req.ID]
	}
	const passID = "01JPAS0000000000000000000Z"

	cases := []struct {
		name                           string
		claimVia, passVia, reqVia      *event.Via
		passBy, session, handle        string
		effect                         string
		passGate, approvalGate, poster bool // whether each gate opens
	}{
		{"claim plain, pass with a via, same session", nil, mxVia("x"), nil, mxHolder, "s1", "p1", "does not pass", false, false, false},
		{"claim with a via, pass plain, same session", mxVia("x"), nil, nil, mxHolder, "s1", "p1", "does not pass", false, false, false},
		{"request and pass with a via, claim plain", nil, mxVia("x"), mxVia("x"), mxHolder, "s1", "p1", "does not pass", false, false, false},
		{"one credential, another session and handle", nil, mxVia("x"), nil, mxHolder, "s2", "p2", "passes: attested", true, false, false},
		{"another credential, with a via", nil, mxVia("x"), nil, mxOther, "s2", "p1", "passes: verified", true, false, false},
		{"another credential, with a via, in the holder's session", nil, mxVia("x"), nil, mxOther, "s1", "p2", "does not pass", false, false, false},
		{"another credential, plain", nil, nil, nil, mxOther, "s2", "p1", "passes: verified", true, false, false},
		{"another credential, plain, in the holder's session", nil, nil, nil, mxOther, "s1", "p2", "does not pass", false, false, false},
		{"no via anywhere, same session", nil, nil, nil, mxHolder, "s1", "p1", "does not pass", false, false, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, item := fold(mxHolder, c.claimVia, c.passVia, c.reqVia, c.passBy, c.session, c.handle)
			if eff := l.Effects[passID]; !strings.HasPrefix(eff, c.effect) {
				t.Fatalf("effect %q, want %q", eff, c.effect)
			}

			if opened := gateRefusal(item, moveGate{Gate: gatePass}) == ""; opened != c.passGate {
				t.Errorf("pass gate opened %v, want %v", opened, c.passGate)
			}

			// The approver list holds the holder's own credential.
			if opened := gateRefusal(item, moveGate{Gate: gateApproval, Approvers: []string{mxHolder, "via:" + mxHolder + ":x"}}) == ""; opened != c.approvalGate {
				t.Errorf("approval gate opened %v, want %v", opened, c.approvalGate)
			}

			if opened := gateRefusal(item, moveGate{Gate: gateApproval, Poster: true}) == ""; opened != c.poster {
				t.Errorf("poster gate opened %v, want %v", opened, c.poster)
			}
		})
	}

	// Another credential approves: the approval gate opens.
	_, item := fold(mxHolder, nil, nil, nil, mxApprover, "s9", "p9")
	if why := gateRefusal(item, moveGate{Gate: gateApproval, Approvers: []string{mxApprover}}); why != "" {
		t.Fatalf("another credential's approval: %s", why)
	}

	if sameStamp("", "") || sameStamp(mxHolder, "") || !sameStamp(" "+mxHolder, strings.ToUpper(mxHolder)) {
		t.Fatal("sameStamp")
	}
}

// One agent session is one participant, whichever credential each of its
// rows went through. The via only refuses: it is read in both directions,
// on the pass, the claim and the card.
func TestOneAgentSessionIsOneParticipantWhateverItsCredential(t *testing.T) {
	const passID = "01JPAS0000000000000000000Y"
	via := func(agent, session string) *event.Via {
		return &event.Via{Host: "claude-code", Session: session, Agent: agent}
	}
	type row struct {
		by, session, handle string
		via                 *event.Via
	}
	plain := func(by, session, handle string) row { return row{by, session, handle, nil} }

	cases := []struct {
		name              string
		card, claim, pass row
		effect            string
		passGate          bool
		listed, poster    bool // the approval gate that lists the pass's author; the poster gate
	}{
		{"the holder passes through a person", plain(mxOther, "s9", "p9"), plain(mxAgent, "s1", "p1"),
			row{mxApprover, "s1", "p1", via(mxAgent, "s1")}, "does not pass", false, false, false},
		{"it posts the card and passes through a person", row{mxApprover, "s1", "p1", via(mxAgent, "s1")}, plain(mxAgent, "s1", "p1"),
			row{mxApprover, "s1", "p1", via(mxAgent, "s1")}, "does not pass", false, false, false},
		{"the claim has the via, the pass is plain", plain(mxAgent, "s1", "p1"), row{mxApprover, "s1", "p1", via(mxAgent, "s1")},
			plain(mxAgent, "s1", "p1"), "does not pass", false, false, false},
		{"one agent through two people", plain(mxOther, "s9", "p9"), row{mxHolder, "s1", "p1", via(mxAgent, "s1")},
			row{mxApprover, "s1", "p1", via(mxAgent, "s1")}, "does not pass", false, false, false},
		{"the agent in another session and handle", plain(mxOther, "s9", "p9"), plain(mxAgent, "s1", "p1"),
			row{mxApprover, "s2", "p2", via(mxAgent, "s2")}, "passes: attested", true, false, false},
		{"the via names the holder in another case", plain(mxOther, "s9", "p9"), plain(mxAgent, "s1", "p1"),
			row{mxApprover, "s1", "p1", via(" "+strings.ToUpper(mxAgent), "s2")}, "does not pass", false, false, false},
		{"the via names only the holder's session", plain(mxOther, "s9", "p9"), plain(mxAgent, "s1", "p1"),
			row{mxApprover, "s2", "p2", via("", "s1")}, "does not pass", false, false, false},
		{"the claim's via names only the pass's session", plain(mxOther, "s9", "p9"), row{mxHolder, "s2", "p2", via("", "s1")},
			plain(mxAgent, "s1", "p1"), "does not pass", false, false, false},
		{"one agent through two people, another session and handle", plain(mxOther, "s9", "p9"), row{mxHolder, "s1", "p1", via(mxAgent, "s1")},
			row{mxApprover, "s2", "p2", via(mxAgent, "s2")}, "passes: attested", true, false, false},
		{"two people, one session, on the vias only", plain(mxOther, "s9", "p9"), row{mxHolder, "", "p1", via("", "s1")},
			row{mxApprover, "", "p2", via("", "s1")}, "does not pass", false, false, false},
		{"a subagent, as another agent identity, in the holder's session", plain(mxOther, "s9", "p9"), plain(mxAgent, "s1", "p1"),
			plain("agent-two", " S1 ", "reviewer"), "does not pass: the holder's own seat, as another identity: ask another session to review", false, false, false},
		{"it posts the card and passes as another identity", plain("agent-two", "s1", "p1"), plain(mxAgent, "s1", "p1"),
			plain("agent-two", "s1", "p1"), "does not pass", false, false, false},
		{"another identity with no session", plain(mxApprover, "", ""), plain(mxAgent, "s1", "p1"),
			plain(mxApprover, "", ""), "passes: verified", true, true, true},
		{"another agent through a person", row{mxApprover, "s2", "p2", via("agent-two", "s2")}, plain(mxAgent, "s1", "p1"),
			row{mxApprover, "s2", "p2", via("agent-two", "s2")}, "passes: verified", true, true, true},
		{"a person, plain, who posted the card", plain(mxApprover, "s2", "p2"), plain(mxAgent, "s1", "p1"),
			plain(mxApprover, "s2", "p2"), "passes: verified", true, true, true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newWorkLog()
			add := func(pos int64, id string, kind event.Kind, r row, parent string, content map[string]any) {
				l.Apply(event.Event{ID: id, Kind: kind, Identity: r.by, By: r.by, Via: r.via, SessionID: r.session, Participant: r.handle,
					ParentID: parent, ReplyTo: parent, Content: mxContent(content)}, pos)
			}
			const cardID, claimID = "01JREQ0000000000000000000Y", "01JCLM0000000000000000000Y"
			add(1, cardID, event.KindPostRequest, c.card, "", map[string]any{"text": "ship it", "stage": "review"})
			add(2, claimID, event.KindPostClaim, c.claim, cardID, map[string]any{"text": "mine"})
			add(3, passID, event.KindPostAssessment, c.pass, claimID, map[string]any{"mark": "verified"})

			item := l.Items[cardID]
			if eff := l.Effects[passID]; !strings.HasPrefix(eff, c.effect) {
				t.Fatalf("effect %q, want %q", eff, c.effect)
			}

			for _, g := range []struct {
				name string
				gate moveGate
				want bool
			}{
				{"pass", moveGate{Gate: gatePass}, c.passGate},
				{"approval", moveGate{Gate: gateApproval, Approvers: []string{passAuthor(item.Passes[0])}}, c.listed},
				{"poster", moveGate{Gate: gateApproval, Poster: true}, c.poster},
			} {
				if opened := gateRefusal(item, g.gate) == ""; opened != g.want {
					t.Errorf("%s gate opened %v, want %v", g.name, opened, g.want)
				}
			}
		})
	}
}

// The poster of a card is its holder when the via of either row names the
// other's agent or session, and the refusal then names no poster to ask.
func TestThePosterIsTheHolderByItsVia(t *testing.T) {
	for _, c := range []struct {
		name       string
		card, hold rowSeat
		want       bool
	}{
		{"the card's via names the holder", rowSeat{Name: "p", Agent: "g"}, rowSeat{Name: "g"}, true},
		{"the claim's via names the poster", rowSeat{Name: "g"}, rowSeat{Name: "p", Agent: "g"}, true},
		{"the card's via names the claim's session", rowSeat{Name: "p", ViaSession: "s"}, rowSeat{Name: "g", Session: "s"}, true},
		{"the claim's via names the card's session", rowSeat{Name: "g", Session: "s"}, rowSeat{Name: "p", ViaSession: "s"}, true},
		{"one session, two identities, no via", rowSeat{Name: "p", Session: "s"}, rowSeat{Name: "g", Session: "s"}, true},
		{"nothing in common", rowSeat{Name: "p", Agent: "x", Session: "1", ViaSession: "1"}, rowSeat{Name: "g", Session: "2"}, false},
		{"empty values are not a match", rowSeat{}, rowSeat{}, false},
	} {
		item := &WorkItem{ByID: "poster", HoldID: "holder", BySeat: c.card, HoldSeat: c.hold}
		if got := posterHolds(item); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		if named := posterName(item) != ""; named == c.want {
			t.Errorf("%s: posterName %q", c.name, posterName(item))
		}
	}
}

// The fold keeps the card's via, so a poster gate knows that the agent that
// holds the card posted it through a person, and names no poster to ask.
func TestAPosterGateNamesNoPosterForTheHoldersOwnCard(t *testing.T) {
	l := newWorkLog()
	card := event.Event{ID: "01JREQ0000000000000000000W", Kind: event.KindPostRequest, Identity: mxApprover, By: mxApprover, SessionID: "s1",
		Via: &event.Via{Host: "claude-code", Session: "s1", Agent: mxAgent}, Content: mxContent(map[string]any{"text": "ship it", "stage": "review"})}
	l.Apply(card, 1)
	l.Apply(event.Event{ID: "01JCLM0000000000000000000W", Kind: event.KindPostClaim, Identity: mxAgent, By: mxAgent, SessionID: "s1", ParentID: card.ID, ReplyTo: card.ID, Content: mxContent(map[string]any{"text": "mine"})}, 2)

	why := gateRefusal(l.Items[card.ID], moveGate{Gate: gateApproval, Poster: true})
	if why == "" || strings.Contains(why, mxApprover) {
		t.Fatalf("poster gate: %q, want a refusal that names no poster", why)
	}
}

// A claim given back leaves no seat behind for the next holder.
func TestAReopenedCardKeepsNoHolderSeat(t *testing.T) {
	l := newWorkLog()
	claim := event.Event{ID: "01JCLM0000000000000000000X", Kind: event.KindPostClaim, Identity: mxAgent, By: mxAgent, SessionID: "s1", Content: mxContent(map[string]any{"text": "mine", "subject": "pkg/x"})}
	l.Apply(claim, 1)
	if l.Items[claim.ID].HoldSeat == (rowSeat{}) {
		t.Fatal("the claim recorded no holder seat")
	}
	l.Apply(event.Event{ID: "01JCLS0000000000000000000X", Kind: event.KindPostClose, Identity: mxAgent, By: mxAgent, SessionID: "s1", ParentID: claim.ID, ReplyTo: claim.ID, Content: mxContent(map[string]any{"text": "yours", "outcome": OutcomeHandedOver})}, 2)
	if got := l.Items[claim.ID].HoldSeat; got != (rowSeat{}) {
		t.Fatalf("the holder seat stayed: %+v", got)
	}
}

// A board folded under other rules is folded again: a cache from the
// fold version before this one is not used. (review of #43, mutation M12)
func TestABoardFoldedBeforeTheViaRuleIsFoldedAgain(t *testing.T) {
	env := Env{DataDir: t.TempDir()}
	old := newWorkLog()
	old.Version, old.Next = 17, 7
	saveWorkCache(env, "chan", old)
	if l, why := loadWorkCacheWhy(env, "chan"); why != reindexOldRules || l.Next != 0 {
		t.Fatalf("an older cache was used: %q, next %d", why, l.Next)
	}

	if workFoldVersion <= 17 {
		t.Fatalf("the fold version did not go up: %d", workFoldVersion)
	}
}
