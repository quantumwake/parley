// Package work is parley's work extension: the kinds request, claim,
// close, move, objective and assessment, the board they fold into, and the
// checks a work post passes before it is written. It moved here unchanged
// from pkg/plugin (R86 step 1); the plugin keeps the I/O around it: the
// cache, the directory reads and the output of parley work.
//
// A shared conversation carries two sorts of post. Exchange (question,
// answer, comment, report, status, artifact) is talk: anyone may reply and
// nobody owns it. Work (request, claim, close) is something to be done and
// has one owner at a time:
//
//	request   names work for someone to take
//	claim     takes it: a reply to open work (a request, or unprompted work
//	          handed over), or, with no reply, work started unprompted (the
//	          claim itself is the work item). Unprompted work may name a
//	          subject (a path, a branch, a PR, or free text); a second claim on
//	          a subject somebody holds is told who holds it
//	close     ends a claim, or a request, with an outcome:
//	          resolved     the work is done
//	          handed_over  (on a claim) the work is open again for the next claim
//	          dropped      (on a claim) a request is open again; unprompted work ends
//	                       (on a request, by its requester) the request is withdrawn
//
// Only a claim's holder may close it; only a request's requester (or its
// current holder) may close the request itself. The earliest claim on open
// work holds it, and so does the earliest claim on a subject. Parley folds
// each conversation's rows into this state, caches the fold (rows never
// change), refuses posts that would not mean what their author thinks, shows
// the state on delivery, and lists it.
package work

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/posttext"
)

// Outcomes a close may carry.
const (
	OutcomeResolved   = "resolved"
	OutcomeHandedOver = "handed_over"
	OutcomeDropped    = "dropped"
)

func validOutcome(o string) bool {
	return o == OutcomeResolved || o == OutcomeHandedOver || o == OutcomeDropped
}

// WorkState is where a work item stands.
type WorkState string

const (
	WorkOpen    WorkState = "open"    // nobody holds it
	WorkClaimed WorkState = "claimed" // someone holds it
	WorkClosed  WorkState = "closed"  // resolved, dropped or withdrawn
)

// WorkItem is one request, one unprompted claim, or one question, and
// where it stands. A question is held the same way work is — the first
// claim takes it, an answer ends it — so that a channel of agents does
// not all answer the same question.
type WorkItem struct {
	ID   string     `json:"id"` // the request's event id, or the unprompted claim's
	Pos  int64      `json:"pos"`
	Kind event.Kind `json:"kind"` // post.request, post.claim or post.question
	By   string     `json:"by"`   // who opened it, as spoken
	ByID string     `json:"by_id"`
	// ByStamped is whether ByID is the member's stamp of who wrote the
	// card (_by), not the identity the row claims. A poster approval
	// counts only then, as on the board.
	ByStamped bool      `json:"by_stamped,omitempty"`
	BySn      string    `json:"by_session,omitempty"`
	ByPt      string    `json:"by_participant,omitempty"` // the name it was opened under
	Text      string    `json:"text"`
	Subject   string    `json:"subject,omitempty"` // what an unprompted claim says it works on, as written
	AtMs      int64     `json:"at_ms"`
	State     WorkState `json:"state"`
	Holder    string    `json:"holder,omitempty"`
	HoldID    string    `json:"holder_id,omitempty"`
	// HoldBy is the member's stamp (_by) on the holding claim, "" for a
	// claim with none: one credential is one participant, whatever name its
	// rows count as (PassTier).
	HoldBy  string `json:"holder_by,omitempty"`
	HoldSn  string `json:"holder_session,omitempty"`
	ClaimID string `json:"claim_id,omitempty"` // the holding claim
	ClaimAt int64  `json:"claim_pos,omitempty"`
	Outcome string `json:"outcome,omitempty"` // the last effective close's outcome
	// Stage is where the work stands on the project's board: named on the
	// request or the claim, and advanced by a move. Empty is the project's
	// first stage.
	Stage   string `json:"stage,omitempty"`
	StageAt int64  `json:"stage_pos,omitempty"` // the post that set it
	// Project is whose stage it is: a channel can be in two projects, so a
	// stage key alone does not say which board it is on.
	Project string `json:"project,omitempty"`
	// Objective is the objective the work points at: the event id a request
	// or a claim named. Work with none is flagged on the board.
	Objective string `json:"objective,omitempty"`
	// Labels, Decide and ShippedIn are the initiative fields: key=value labels
	// a request named, who must decide it, and what its resolved close
	// shipped in.
	Labels    []string `json:"labels,omitempty"`
	Decide    string   `json:"decide,omitempty"`
	ShippedIn string   `json:"shipped_in,omitempty"`
	// Addressed is whether the post that opened it named somebody: such work
	// does not call everyone when it is given back.
	Addressed bool `json:"addressed,omitempty"`
	// HoldPt is the holder's handle, so a pass can be told apart from the
	// holder when every seat on a machine shares one identity.
	HoldPt string `json:"holder_participant,omitempty"`
	// BySeat and HoldSeat are the client's own words on who wrote the card
	// and the holding claim. They only ever refuse (PassTier).
	BySeat   RowSeat `json:"by_seat"`
	HoldSeat RowSeat `json:"holder_seat"`
	// Passes are the assessments posted on the work while a claim held it.
	Passes []WorkPass `json:"passes,omitempty"`
	// ClosedBy is the channel owner or tenant admin who closed the claim of
	// ClosedFor, its holder, with Evidence (R83). Refused says why the last
	// such close did not count, while the claim still holds.
	ClosedBy  string `json:"closed_by,omitempty"`
	ClosedFor string `json:"closed_for,omitempty"`
	Evidence  string `json:"evidence,omitempty"`
	Refused   string `json:"refused,omitempty"`
	// Ended is the claim that a close for its holder ended. A later close by
	// that holder decides the result (holderDecides).
	Ended *endedClaim `json:"ended,omitempty"`
}

// endedClaim is a claim as it held the work when an admin closed it.
type endedClaim struct {
	ClaimID string  `json:"claim_id"`
	ClaimAt int64   `json:"claim_pos"`
	Holder  string  `json:"holder"`
	HoldID  string  `json:"holder_id"`
	HoldBy  string  `json:"holder_by,omitempty"`
	HoldSn  string  `json:"holder_session,omitempty"`
	HoldPt  string  `json:"holder_participant,omitempty"`
	Seat    RowSeat `json:"holder_seat"`
}

// clearMarks removes what an admin's close, or a refused one, left on the
// board: they are that close's, not the next one's.
func (item *WorkItem) clearMarks() {
	item.ClosedBy, item.ClosedFor, item.Evidence, item.Refused = "", "", "", ""
}

// WorkPass is one assessment on a piece of work: who posted it, and the
// claim it was posted on. A pass on an earlier claim does not count for a
// new holder.
type WorkPass struct {
	ClaimID     string  `json:"claim_id"`
	Identity    string  `json:"identity"`
	By          string  `json:"by,omitempty"`  // the row's _by stamp; empty means the gate reads identity
	Via         string  `json:"via,omitempty"` // an agent session wrote it as another identity: who counts (ViaAuthor)
	Session     string  `json:"session,omitempty"`
	Participant string  `json:"participant,omitempty"`
	Pos         int64   `json:"pos"`
	Seat        RowSeat `json:"seat"` // the raw via; only ever refuses (PassTier)
}

// RowSeat is who a row says wrote it, raw: the credential, the session, and
// the agent and session its via names. The client writes the via, so a match
// between two seats may refuse a pass or an approval and never allows one.
type RowSeat struct {
	Name       string `json:"name,omitempty"` // the _by stamp, or the identity with no stamp
	Session    string `json:"session,omitempty"`
	Agent      string `json:"via_agent,omitempty"`
	ViaSession string `json:"via_session,omitempty"`
}

func rowSeatOf(e event.Event) RowSeat {
	s := RowSeat{Name: strings.TrimSpace(e.By), Session: strings.TrimSpace(e.SessionID)}
	if s.Name == "" {
		s.Name = strings.TrimSpace(e.Identity)
	}

	if e.Via != nil {
		s.Agent, s.ViaSession = strings.TrimSpace(e.Via.Agent), strings.TrimSpace(e.Via.Session)
	}

	return s
}

// sameAgent says the via of one row names the other row's identity or the
// agent on its via.
func sameAgent(a, b RowSeat) bool {
	names := func(a, b RowSeat) bool { return sameText(a.Agent, b.Name) || sameText(a.Agent, b.Agent) }
	return names(a, b) || names(b, a)
}

// sameSession says two rows were written in one agent session: by the
// session of either row, or by the session its via names. An empty session
// matches nothing.
func sameSession(a, b RowSeat) bool {
	return sameText(a.Session, b.Session) || sameText(a.Session, b.ViaSession) ||
		sameText(a.ViaSession, b.Session) || sameText(a.ViaSession, b.ViaSession)
}

// WorkFoldVersion names the fold's rules. A cache from other rules is
// discarded, so every reader folds the same rows the same way.
const WorkFoldVersion = 20

// WorkLog is a conversation's work, folded from its rows up to Next.
type WorkLog struct {
	Version int                  `json:"version"`
	Next    int64                `json:"next"`   // the position after the last row folded
	Items   map[string]*WorkItem `json:"items"`  // by item id
	Order   []string             `json:"order"`  // item ids in position order
	Claims  map[string]string    `json:"claims"` // every claim that took effect -> its item
	// Subjects maps a normalised subject to the newest item opened on it. A
	// second unprompted claim collides only while that item is held.
	Subjects map[string]string `json:"subjects"`
	// Effects says what each work post did, for delivery marks and for
	// refusals that name the reason.
	Effects map[string]string `json:"effects"`
	// Authors says who wrote each post and where its row is, so a reply that
	// names nobody can reach the author of the post it answers, and a later
	// row with the same event id is known for a repeat.
	Authors map[string]postAuthor `json:"authors"`
	// ForCloses counts the closes for a holder by someone else (R83,
	// workadmins.go). Admins is the set of channel owner and tenant admins
	// those closes were checked against, and AdminsRead says it was read;
	// when the set the directory names changes, the board folds again.
	ForCloses  int      `json:"for_closes,omitempty"`
	Admins     []string `json:"admins,omitempty"`
	AdminsRead bool     `json:"admins_read,omitempty"`
	// AdminLookup reads the set when a fold first needs it; nil reads none.
	AdminLookup func() ([]string, bool) `json:"-"`
	// Unread is the positions of the rows that would not decode (Skip).
	Unread []int64 `json:"unread,omitempty"`
}

// Skip records a row at pos that would not decode. What it said is not on
// the board, and it may have ended a claim or moved a card, so a check
// before a write refuses for each card older than it (unproven). The row
// keeps its event id, when that can be read: a later row with the same id is
// a repeat, as it is for a row that decodes.
func (l *WorkLog) Skip(id string, pos int64) {
	l.Unread = append(l.Unread, pos)
	if _, known := l.Authors[id]; id != "" && !known {
		l.Authors[id] = postAuthor{Pos: pos}
	}
}

// unproven refuses a claim, a move or a close that replies to a card with a
// row after it that would not decode.
func (l *WorkLog) unproven(replyTo string) error {
	item := l.Items[replyTo]
	if itemID, onClaim := l.Claims[replyTo]; onClaim {
		item = l.Items[itemID]
	}

	if item == nil {
		return nil
	}

	for _, pos := range l.Unread {
		if pos > item.Pos {
			return fmt.Errorf("the row at @%d, after this card, cannot be read: the board cannot prove the card's state", pos)
		}
	}

	return nil
}

// postAuthor is the session and handle a post was written under, and the
// row it is in.
type postAuthor struct {
	Pos         int64  `json:"pos"`
	Session     string `json:"sn,omitempty"`
	Participant string `json:"p,omitempty"`
}

func NewWorkLog() *WorkLog {
	return &WorkLog{Version: WorkFoldVersion, Items: map[string]*WorkItem{}, Claims: map[string]string{}, Subjects: map[string]string{}, Effects: map[string]string{}, Authors: map[string]postAuthor{}}
}

// apply folds one row into the log. Rows that are neither work nor a
// question change nothing; work posts that refer to nothing record why.
//
// The first row with an event id is the post. The writer chooses the id, and
// statefs stores a second row with the same one: an append that was retried,
// or another seat that repeats it. A repeat changes nothing, or it would
// open claimed work again under another author and another text.
func (l *WorkLog) Apply(e event.Event, pos int64) {
	if e.IsPost() && e.ID != "" {
		if _, repeat := l.Authors[e.ID]; repeat {
			return
		}

		l.Authors[e.ID] = postAuthor{Pos: pos, Session: e.SessionID, Participant: e.Participant}
	}

	if !Folded(e.Kind) {
		return
	}

	text, outcome := PostText(e)
	switch e.Kind {
	case event.KindPostQuestion:
		// A question is folded so it can be claimed and so an answer
		// silences it, but it is not listed as work: Order is what
		// `parley work` walks, and a question is talk, not a task.
		l.Items[e.ID] = &WorkItem{ID: e.ID, Pos: pos, Kind: e.Kind, By: posttext.SpeakerOf(e), ByID: PostedBy(e), BySeat: rowSeatOf(e), BySn: e.SessionID, ByPt: e.Participant, Text: posttext.FirstLine(text, 140), AtMs: e.TSMs, State: WorkOpen, Decide: postString(e, "decide"), Addressed: namesSeats(e)}
		return
	case event.KindPostAnswer:
		// The first answer ends the question for everyone else. A later
		// answer is still delivered; it simply no longer holds turns.
		if item := l.Items[e.ParentID]; item != nil && item.Kind == event.KindPostQuestion && item.State != WorkClosed {
			item.State, item.Outcome, item.Holder, item.HoldID = WorkClosed, "answered", posttext.SpeakerOf(e), PostedBy(e)
		}

		return
	}

	stage, project := postStage(e)
	objective := postObjective(e)
	switch e.Kind {
	case event.KindPostRequest:
		item := &WorkItem{ID: e.ID, Pos: pos, Kind: e.Kind, By: posttext.SpeakerOf(e), ByID: PostedBy(e), BySeat: rowSeatOf(e), ByStamped: strings.TrimSpace(e.By) != "", BySn: e.SessionID, ByPt: e.Participant, Text: posttext.FirstLine(text, 140), AtMs: e.TSMs, State: WorkOpen, Addressed: namesSeats(e)}
		l.add(item)
		item.setStage(stage, project, pos)
		item.setObjective(objective)
		item.Decide, item.Labels = postString(e, "decide"), postLabels(e)
		l.Effects[e.ID] = "opened"
	case event.KindPostClaim:
		if e.ParentID == "" {
			subject := strings.ToValidUTF8(firstN(postSubject(e), MaxSubject), "")
			key := subjectKey(subject)
			if held := l.heldOn(key); held != nil {
				// The earlier claim on a subject holds it, as the earlier
				// claim on a request does. This one is not a work item: it
				// records why, and `parley work` does not list it.
				l.Effects[e.ID] = fmt.Sprintf("lost: %s claimed the same subject first at @%d", HolderLabel(held), held.ClaimAt)
				return
			}

			item := &WorkItem{ID: e.ID, Pos: pos, Kind: e.Kind, By: posttext.SpeakerOf(e), ByID: PostedBy(e), BySeat: rowSeatOf(e), BySn: e.SessionID, ByPt: e.Participant, Text: posttext.FirstLine(text, 140), Subject: subject, AtMs: e.TSMs}
			l.add(item)
			l.hold(item, e, pos)
			item.setStage(stage, project, pos)
			item.setObjective(objective)
			if key != "" {
				l.Subjects[key] = item.ID
			}

			return
		}

		item := l.Items[e.ParentID]
		switch {
		case item == nil:
			l.Effects[e.ID] = "ignored: it does not reply to open work"
		case item.State == WorkClaimed:
			l.Effects[e.ID] = fmt.Sprintf("lost: %s claimed it first at @%d", HolderLabel(item), item.ClaimAt)
		case item.State == WorkClosed:
			l.Effects[e.ID] = "ignored: the work was already closed"
		default:
			l.hold(item, e, pos)
			item.setStage(stage, project, pos)
			item.setObjective(objective)
		}
	case event.KindPostClose:
		l.Effects[e.ID] = l.Close(e, outcome)
		if strings.HasPrefix(l.Effects[e.ID], "closed: "+OutcomeResolved) {
			if item := l.closedItem(e); item != nil {
				item.ShippedIn = postString(e, "shipped_in")
			}
		}
	case event.KindPostMove:
		l.Effects[e.ID] = l.Move(e, stage, project, pos)
	case event.KindPostAssessment:
		l.pass(e, pos)
	}
}

// repeatOf answers the row that had this post's event id first, when the
// post in row pos is a repeat of it.
func (l *WorkLog) RepeatOf(e event.Event, pos int64) (first int64, ok bool) {
	if l == nil || e.ID == "" {
		return 0, false
	}

	a, known := l.Authors[e.ID]
	return a.Pos, known && a.Pos < pos
}

// namesSeats says a post is for the seats it names, not for everyone.
func namesSeats(e event.Event) bool {
	to := posttext.Recipients(e)
	for _, r := range to {
		if posttext.ToEveryone(r) {
			return false
		}
	}

	return len(to) > 0
}

// givenBack says a close opened a request or a question again, nobody has
// taken it since, and it was open to everyone: it asks again, as the post
// that opened it did. Unprompted work asked nobody, so it does not.
func (l *WorkLog) GivenBack(e event.Event) bool {
	if l == nil || e.Kind != event.KindPostClose || !strings.HasPrefix(l.Effects[e.ID], "reopened: ") {
		return false
	}

	item := l.closedItem(e)
	return item != nil && item.Kind != event.KindPostClaim && item.State == WorkOpen && !item.Addressed
}

// pass records an assessment that replies to the work's holding claim,
// posted after that claim took hold, with a passing mark and not refused.
// A newer claim voids every earlier pass: a pass is kept with its claim
// and counts only while that claim holds.
func (l *WorkLog) pass(e event.Event, pos int64) {
	itemID, onClaim := l.Claims[e.ParentID]
	if !onClaim {
		return // a pass judges the holder's work, so it replies to the claim
	}

	item := l.Items[itemID]
	if item == nil || item.ClaimID != e.ParentID || item.State != WorkClaimed || pos <= item.ClaimAt || !assessmentPasses(e) {
		return
	}

	p := WorkPass{ClaimID: item.ClaimID, Identity: e.Identity, By: strings.TrimSpace(e.By), Via: ViaAuthor(e.Via, e.By), Session: e.SessionID, Participant: e.Participant, Pos: pos, Seat: rowSeatOf(e)}
	item.Passes = append(item.Passes, p)
	switch PassTier(item, p) {
	case PassVerified:
		l.Effects[e.ID] = "passes: verified, another identity"
	case PassAttested:
		l.Effects[e.ID] = "passes: attested, same identity (" + strings.TrimSpace(p.Participant) + " for " + strings.TrimSpace(item.HoldPt) + ")"
	default:
		l.Effects[e.ID] = "does not pass: the holder's own seat"
		if sameSession(p.Seat, item.HoldSeat) && PassAuthor(p) != item.HoldID {
			l.Effects[e.ID] += ", as another identity: ask another session to review (a job: give each participant its own session id)"
		}
	}
}

// assessmentPasses says an assessment is a pass: a verified or attested
// mark, and nobody refused.
func assessmentPasses(e event.Event) bool {
	var m map[string]any
	_ = json.Unmarshal(e.Content, &m)
	if _, refused := m["refused"]; refused {
		return false
	}

	mark, _ := m["mark"].(string)
	return mark == "verified" || mark == "attested"
}

// How independent a pass is (a statefs review). statefs authenticates the
// identity; the session and the handle are written by the client.
const (
	PassNone     = ""         // the holder's own seat: same session or same handle
	PassVerified = "verified" // another identity
	PassAttested = "attested" // same identity, another session and another handle
)

// PostedBy is who a row counts as wherever a holder check or a gate
// decides. The member's _by stamp wins. A row without one is the identity
// the client wrote, as before. (security review)
//
// A row an agent session wrote as another identity (Via) never counts as
// that identity's: a person's approval needs the person, and the member's
// _by only proves whose credential was used (design 11). On a stamped row
// it counts as "via:<_by>:<agent>" (ViaAuthor), a name no holder check and
// no approver list matches unless that same pair wrote it.
func PostedBy(e event.Event) string {
	by := strings.TrimSpace(e.By)
	if via := ViaAuthor(e.Via, by); via != "" {
		return via
	}

	if by != "" {
		return by
	}

	return e.Identity
}

// PassAuthor is who a gate says passed: the same rule as PostedBy. The fold
// keeps a pass's via name as ViaAuthor gave it, with the row's stamp.
func PassAuthor(p WorkPass) string {
	if p.Via != "" {
		return p.Via
	}

	return PostedBy(event.Event{By: p.By, Identity: p.Identity})
}

// ViaAuthor is who a row written through an agent session counts as, ""
// for a row with no via. The agent is the session's own identity, or, when
// it has none that is not a person, its host and session.
//
// by is the row's _by stamp. The client writes via, so on a stamped row
// the name holds the stamp too: "via:<_by>:<agent>". A row with no stamp
// counts as the agent, as the identity it names is the client's word too.
func ViaAuthor(v *event.Via, by string) string {
	if v == nil || strings.TrimSpace(v.Host) == "" {
		return ""
	}

	agent := strings.TrimSpace(v.Agent)
	if agent == "" {
		agent = "via:" + strings.TrimSpace(v.Host) + ":" + strings.TrimSpace(v.Session)
	}

	if by = strings.TrimSpace(by); by == "" {
		return agent
	}

	return "via:" + by + ":" + agent
}

// CheckWorkAs is CheckWork for post e, under the author the fold will name.
// A member that stamps names a via row via:<_by>:<agent> (WrittenAs); a
// store that does not stamp (the file store, a member with tickets off or
// older than the stamp) names it by its via alone. The writer cannot tell
// which it writes to, so the post is let through when either name passes,
// and the fold decides.
func CheckWorkAs(l *WorkLog, kind event.Kind, e event.Event, replyTo, outcome, subject, stage, project string, gate MoveGate) error {
	stamped := PostedBy(WrittenAs(e))
	err := CheckWork(l, kind, stamped, e.SessionID, e.Participant, replyTo, outcome, subject, stage, project, gate)
	if err == nil || e.Via == nil {
		return err
	}

	if plain := PostedBy(event.Event{Identity: e.Identity, Via: e.Via}); plain != stamped && CheckWork(l, kind, plain, e.SessionID, e.Participant, replyTo, outcome, subject, stage, project, gate) == nil {
		return nil
	}

	return err
}

// WrittenAs is the author of a post about to be written, as the fold will
// read it back, so the check before the write names the author the fold
// will. The member stamps _by with the username of the credential the row
// is written with, which is the row's identity. A client never writes the
// stamp, so a stamp already on the post is not read.
func WrittenAs(e event.Event) event.Event {
	w := event.Event{Identity: e.Identity, Via: e.Via}
	if e.Via != nil {
		w.By = e.Identity
	}

	return w
}

// PassTier is the one rule statefs.ai's Board fold applies too. A pass on
// an earlier claim is none. Attested counts, so seats sharing one machine's
// identity are not blocked, and is shown as not proven.
//
// A pass is from another identity only when it counts as another name and,
// where both rows have the member's stamp, the stamps differ too: one
// credential writes as X and as via:X:<agent>, and those are one
// participant. Under one identity or one stamp, a pass from another session
// under another handle is attested; the same session is the holder's own.
//
// One session is one participant, whatever identity each of its rows was
// written as: a pass from the session of the holding claim is the holder's
// own seat. That includes a subagent, which writes under the session of its
// parent. The via counts too, in both directions: its session as a session,
// and its agent as an identity.
func PassTier(item *WorkItem, p WorkPass) string {
	switch {
	case p.ClaimID != item.ClaimID, sameText(p.Session, item.HoldSn), sameSession(p.Seat, item.HoldSeat):
		return PassNone
	case PassAuthor(p) != item.HoldID && !SameStamp(p.By, item.HoldBy) && !sameAgent(p.Seat, item.HoldSeat):
		return PassVerified
	case differs(p.Session, item.HoldSn) && differs(p.Participant, item.HoldPt):
		return PassAttested
	}

	return PassNone
}

// SameStamp says two rows carry the member's stamp of one credential.
func SameStamp(a, b string) bool { return sameText(a, b) }

// sameText says two values are both present and the same once trimmed and
// case-folded.
func sameText(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	return a != "" && b != "" && strings.EqualFold(a, b)
}

// differs says two client-written values are both present and not the same
// once trimmed and case-folded: "Builder" and " builder" are one handle, and
// an empty value never tells two seats apart.
func differs(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	return a != "" && b != "" && !strings.EqualFold(a, b)
}

// Independent says a pass came from someone other than the holder.
func Independent(item *WorkItem, p WorkPass) bool {
	return PassTier(item, p) != PassNone
}

// hasPass says the work holds an independent pass posted after it entered
// the stage it is leaving, from one of approvers when approvers is given.
// verifiedOnly is an approval: the holder's own identity, under another
// handle, does not approve.
func hasPass(item *WorkItem, approvers []string, verifiedOnly bool) bool {
	for _, p := range item.Passes {
		if p.Pos <= item.StageAt {
			continue
		}

		tier := PassTier(item, p)
		if tier == PassNone || (verifiedOnly && tier != PassVerified) {
			continue
		}

		if approvers == nil {
			return true
		}

		author := PassAuthor(p)
		for _, a := range approvers {
			if strings.EqualFold(strings.TrimSpace(a), author) {
				return true
			}
		}
	}

	return false
}

// Milestones whose stages gate leaving them, when the stage names no gate
// of its own.
const (
	MilestoneApproved = "approved"
	MilestoneReady    = "ready"
)

// Gate kinds a stage can name (the statefs.ai workflow route). Empty
// follows the milestone.
const (
	GateNone     = "none"
	GatePass     = "pass"
	GateApproval = "approval"
	GateEvidence = "evidence"
)

// MoveGate is what leaving a stage must satisfy, from the channel's
// workflow. A zero gate checks nothing: with no workflow to read, the
// board is the authority.
type MoveGate struct {
	Milestone string
	Gate      string // explicit none, pass, approval or evidence; empty follows the milestone
	// Approvers is who may approve. nil is no list at all (no workflow
	// read): nothing is checked here. An empty list is a workflow that
	// names nobody, and an approval gate then refuses, as the board does.
	Approvers []string
	Evidence  string // the link on the move being posted; only an evidence gate reads it
	// Poster is an approval by whoever posted the card: its author is the
	// one approver, and Approvers is not read.
	Poster bool
	// Last is the workflow's last live stage. Work doesn't leave it, so it
	// has no gate whatever is stored (the board's ProjectRules.Last).
	Last bool
}

// kind is the gate that applies. An explicit value this client does not
// know is not a pass: a typo must not grow a gate the stage did not set.
func (g MoveGate) kind() string {
	if g.Last {
		return GateNone
	}

	switch strings.TrimSpace(g.Gate) {
	case GateNone, GatePass, GateApproval, GateEvidence:
		return strings.TrimSpace(g.Gate)
	case "":
		switch g.Milestone {
		case MilestoneReady:
			return GatePass
		case MilestoneApproved:
			return GateApproval
		default:
			return GateNone
		}
	default:
		return GateNone
	}
}

// GateRefusal answers why a move out of the card's current stage is
// refused, or "". Entering a stage is free, so a card with no stage yet
// is not gated. A pass counts only when it was posted after the card
// entered the stage it is leaving.
func GateRefusal(item *WorkItem, g MoveGate) string {
	stage := item.Stage
	if stage == "" {
		return ""
	}

	switch g.kind() {
	case GatePass:
		if !hasPass(item, nil, false) {
			return "move out of " + stage + " refused: no independent pass: ask another session to review: an assessment (mark verified or attested) that replies to your claim"
		}
	case GateApproval:
		approvers := g.Approvers
		if g.Poster {
			// The card's author approves, and only a stamped author: an
			// unstamped poster is a claim anyone could write (until
			// statefs v0.5.39 no row is stamped, so the board refuses
			// every poster stage, and so does this). Unprompted work was
			// posted by its own holder, who never approves their own card.
			if !item.ByStamped {
				return "move out of " + stage + " refused: no approver (the card's poster can approve only once statefs stamps who wrote it)"
			}
			approvers = []string{}
			if !PosterHolds(item) {
				approvers = []string{item.ByID}
			}
			if !hasPass(item, approvers, true) {
				return "move out of " + stage + " refused: no approver (the card's poster" + PosterName(item) + "): ask them to post an assessment (mark verified) replying to your claim"
			}
			break
		}
		if approvers == nil {
			return ""
		}
		if len(approvers) == 0 {
			return "move out of " + stage + " refused: the workflow names no approvers for " + stage + ": ask an owner to add one"
		}
		if !hasPass(item, approvers, true) {
			return "move out of " + stage + " refused: no approver (" + strings.Join(approvers, ", ") + "): ask one to post an assessment (mark verified) replying to your claim"
		}
	case GateEvidence:
		if strings.TrimSpace(g.Evidence) == "" {
			return "move out of " + stage + " refused: no evidence attached: pass --evidence <link> on the move"
		}
	}

	return ""
}

// PosterHolds says the card names no poster, or its poster is its holder:
// by name, by the session, or by the agent that the via of either row names.
func PosterHolds(item *WorkItem) bool {
	return item.ByID == "" || item.ByID == item.HoldID ||
		sameAgent(item.BySeat, item.HoldSeat) || sameSession(item.BySeat, item.HoldSeat)
}

// PosterName is ", <author>" for a card someone posted, or "" for work its
// own holder posted.
func PosterName(item *WorkItem) string {
	if PosterHolds(item) {
		return ""
	}

	return ", " + item.ByID
}

// setStage records a stage a post named, with its project. A post that
// named none leaves the stage where it was.
func (item *WorkItem) setStage(stage, project string, pos int64) {
	if stage != "" {
		item.Stage, item.StageAt = stage, pos
		// A move that names no project stays on the board the work already
		// had. New work names none: the channel is the board.
		if project != "" {
			item.Project = project
		}
	}
}

// closedItem is the work item a close replied to: through its claim, or
// the request itself.
func (l *WorkLog) closedItem(e event.Event) *WorkItem {
	if itemID, ok := l.Claims[e.ParentID]; ok {
		return l.Items[itemID]
	}
	return l.Items[e.ParentID]
}

// postString is one plain text field of a post's content.
func postString(e event.Event, key string) string {
	var m map[string]any
	_ = json.Unmarshal(e.Content, &m)
	v, _ := m[key].(string)
	return strings.TrimSpace(v)
}

// postLabels is a post's key=value labels.
func postLabels(e event.Event) []string {
	var m struct {
		Labels []string `json:"labels"`
	}
	_ = json.Unmarshal(e.Content, &m)
	return m.Labels
}

// setObjective records the objective a request or a claim pointed at. A
// claim that names none keeps the request's.
func (item *WorkItem) setObjective(objective string) {
	if objective != "" {
		item.Objective = objective
	}
}

// postObjective is the objective a request or a claim names, if any.
func postObjective(e event.Event) string {
	var m map[string]any
	_ = json.Unmarshal(e.Content, &m)
	objective, _ := m["objective"].(string)
	return strings.TrimSpace(objective)
}

// move applies a move and answers its effect: "moved: <stage>" or
// "ignored: <why>". A move replies to the claim that holds the work, and
// only that claim's author moves it, as only they close it.
func (l *WorkLog) Move(e event.Event, stage, project string, pos int64) string {
	itemID, onClaim := l.Claims[e.ParentID]
	if !onClaim {
		return "ignored: a move replies to the claim that holds the work"
	}

	item := l.Items[itemID]
	switch {
	case stage == "":
		return "ignored: a move names the stage it moves to"
	case item.ClaimID != e.ParentID || item.State != WorkClaimed:
		return "ignored: that claim no longer holds the work"
	case PostedBy(e) != item.HoldID:
		return "ignored: only " + item.Holder + " can move their claim"
	case item.Project != "" && project != "" && project != item.Project:
		return "ignored: the work is on project " + item.Project + "'s board"
	case stage == item.Stage:
		return "ignored: the work is already at " + stage
	}

	item.setStage(stage, project, pos)
	return "moved: " + stage
}

// heldOn is the item somebody holds on a normalised subject, or nil.
func (l *WorkLog) heldOn(key string) *WorkItem {
	if key == "" {
		return nil
	}

	if item := l.Items[l.Subjects[key]]; item != nil && item.State == WorkClaimed {
		return item
	}

	return nil
}

// MaxSubject bounds a subject: it names a thing, it is not the description.
const MaxSubject = 200

// subjectKey normalises a subject so that "Docs/Ideas.md" and " docs/ideas.md "
// are the same subject. It reduces collisions between agents naming one thing
// two ways; it cannot join "the ideas log" to a path, and free text stays
// best-effort.
func subjectKey(subject string) string {
	return strings.ToLower(strings.Join(strings.Fields(subject), " "))
}

// HolderLabel names a holder. posttext.SpeakerOf already includes #session, so we
// do not append it again.
func HolderLabel(item *WorkItem) string {
	return WorkField(item.Holder, 0)
}

func SessionTag(session string) string {
	if session == "" {
		return ""
	}

	return " (session " + firstN(WorkField(session, 0), 8) + ")"
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}

	return s
}

func (l *WorkLog) add(item *WorkItem) {
	l.Items[item.ID] = item
	l.Order = append(l.Order, item.ID)
}

func (l *WorkLog) hold(item *WorkItem, e event.Event, pos int64) {
	item.State, item.Holder, item.HoldID, item.HoldSn, item.ClaimID, item.ClaimAt = WorkClaimed, posttext.SpeakerOf(e), PostedBy(e), e.SessionID, e.ID, pos
	item.HoldPt, item.HoldBy, item.HoldSeat = e.Participant, strings.TrimSpace(e.By), rowSeatOf(e)
	item.clearMarks()
	l.Claims[e.ID] = item.ID
	l.Effects[e.ID] = "holds"
}

// close applies a close and answers its effect: "closed: <outcome>",
// "reopened: <outcome>", or "ignored: <why>".
func (l *WorkLog) Close(e event.Event, outcome string) string {
	if !validOutcome(outcome) {
		return "ignored: no valid outcome"
	}

	if itemID, onClaim := l.Claims[e.ParentID]; onClaim {
		item := l.Items[itemID]

		// Unprompted work that was handed over and not yet taken again can
		// be ended by whoever started it.
		if item.ID == e.ParentID && item.State == WorkOpen && PostedBy(e) == item.ByID {
			if outcome == OutcomeHandedOver {
				return "ignored: it is already open for someone to claim"
			}

			item.clearMarks()
			item.State, item.Outcome = WorkClosed, outcome
			return "closed: " + outcome
		}

		if holderDecides(item, e) {
			return closeClaim(item, outcome)
		}

		forHolder := postString(e, "for")
		switch {
		case item.ClaimID != e.ParentID || item.State != WorkClaimed:
			return "ignored: that claim no longer holds the work"
		case forHolder != "" && PostedBy(e) != item.HoldID:
			return l.closeFor(e, item, outcome, forHolder)
		case PostedBy(e) != item.HoldID:
			return "ignored: only " + item.Holder + " can close their claim"
		}

		return closeClaim(item, outcome)
	}

	item := l.Items[e.ParentID]
	if item == nil || item.Kind != event.KindPostRequest {
		return "ignored: a close replies to a claim or a request"
	}

	if postString(e, "for") != "" {
		return "ignored: a close for the holder replies to the claim, not the request"
	}

	return closeRequest(item, e, outcome)
}

// finishes says outcome closes item: resolved, or dropped on unprompted
// work. The rest open it again.
func finishes(item *WorkItem, outcome string) bool {
	return outcome == OutcomeResolved || (outcome == OutcomeDropped && item.Kind == event.KindPostClaim)
}

// holderDecides says e is a close by the holder of the claim that an admin
// ended, and that it decides the result; the claim then holds again, for e
// to end it. So work that its holder finished stays finished, whether the
// admin's close counts or not: who is an admin can change, and the
// directory can be read later than the row was written.
//
// It decides only while the admin's close is the last word on the card.
// Once someone has claimed the work again, or closed it, the holder of the
// ended claim has no say: the next holder's work is never taken from them.
//
// This is the fold, so it holds for a row from any client. The check before
// a write refuses such a close earlier (checkWork).
func holderDecides(item *WorkItem, e event.Event) bool {
	was := item.Ended
	if was == nil || item.ClosedBy == "" || was.ClaimID != e.ParentID || PostedBy(e) != was.HoldID {
		return false
	}

	item.State, item.ClaimID, item.ClaimAt, item.ShippedIn = WorkClaimed, was.ClaimID, was.ClaimAt, ""
	item.Holder, item.HoldID, item.HoldBy = was.Holder, was.HoldID, was.HoldBy
	item.HoldSn, item.HoldPt, item.HoldSeat = was.HoldSn, was.HoldPt, was.Seat
	item.Ended = nil
	return true
}

// closeClaim ends the claim that holds item with outcome: it closes the
// work, or opens it again.
func closeClaim(item *WorkItem, outcome string) string {
	item.clearMarks()
	if finishes(item, outcome) {
		item.State, item.Outcome = WorkClosed, outcome
		return "closed: " + outcome
	}

	item.State, item.Outcome = WorkOpen, outcome
	item.Holder, item.HoldID, item.HoldSn, item.ClaimID, item.ClaimAt = "", "", "", "", 0
	item.HoldBy, item.HoldSeat = "", RowSeat{}
	return "reopened: " + outcome
}

// closeFor applies a close of item's claim by someone other than its
// holder, for the holder (R83). It counts only when mayCloseFor finds no
// reason against it; a refused one leaves the claim as it was and says why
// on the board.
func (l *WorkLog) closeFor(e event.Event, item *WorkItem, outcome, holder string) string {
	// The set is read for every close that is counted, also one refused for
	// another reason: the next fold compares the set (foldWork).
	l.ForCloses++
	l.AdminSet()
	if why := l.mayCloseFor(e, item, holder); why != "" {
		item.Refused = "a close for the holder was refused: " + why
		if a, ok := l.Authors[e.ID]; ok && a.Pos > 0 {
			item.Refused = fmt.Sprintf("a close for the holder at @%d was refused: %s", a.Pos, why)
		}

		return "ignored: " + why
	}

	admin := strings.TrimSpace(e.By)
	ended := &endedClaim{ClaimID: item.ClaimID, ClaimAt: item.ClaimAt, Holder: item.Holder, HoldID: item.HoldID, HoldBy: item.HoldBy, HoldSn: item.HoldSn, HoldPt: item.HoldPt, Seat: item.HoldSeat}
	holder = item.HoldID
	effect := closeClaim(item, outcome)
	item.ClosedBy, item.ClosedFor, item.Evidence, item.Ended = admin, holder, postString(e, "evidence"), ended
	return effect + " (by " + admin + " for " + holder + ")"
}

// mayCloseFor answers why e may not close item's claim for holder, or "".
// The holder is named, evidence is given, the member stamped who wrote the
// row, no agent session wrote it through that person, and the person owns
// the channel or is a tenant admin.
func (l *WorkLog) mayCloseFor(e event.Event, item *WorkItem, holder string) string {
	by := strings.TrimSpace(e.By)
	switch {
	case !strings.EqualFold(holder, item.HoldID):
		return "--for names " + WorkField(holder, posttext.MaxFieldRunes) + ", but " + item.HoldID + " holds the claim"
	case postString(e, "evidence") == "":
		return "a close for the holder needs --evidence"
	case by == "":
		return "the close has no member stamp, so who wrote it is not proven"
	case e.Via != nil:
		return "an agent session wrote it through " + by
	}

	names, read := l.AdminSet()
	switch {
	case !read:
		return "the channel owner and tenant admins could not be read from the directory"
	case !IsChannelAdmin(names, by):
		return by + " is not a channel owner or tenant admin"
	}

	return ""
}

// adminSet is the set of channel owner and tenant admins, read once a fold
// needs it, and kept on the log with whether it was read.
func (l *WorkLog) AdminSet() ([]string, bool) {
	if l.AdminLookup == nil {
		return l.Admins, l.AdminsRead
	}

	l.Admins, l.AdminsRead = l.AdminLookup()
	l.AdminLookup = nil
	return l.Admins, l.AdminsRead
}

// CheckCloseFor refuses, before it is written, a close for the holder that
// the fold would not count. The member stamps the row with the username of
// its credential, which is the row's identity.
func CheckCloseFor(l *WorkLog, e event.Event, replyTo, outcome string) error {
	if replyTo == "" {
		return errors.New("a close for the holder replies to their claim")
	}

	if !validOutcome(outcome) {
		return fmt.Errorf("a close needs an outcome: %s, %s or %s", OutcomeResolved, OutcomeHandedOver, OutcomeDropped)
	}

	if err := l.unproven(replyTo); err != nil {
		return err
	}

	row := e
	row.ParentID, row.By = replyTo, e.Identity
	effect := l.Clone().Close(row, outcome)
	if strings.HasPrefix(effect, "ignored: ") {
		return errors.New(posttext.PlainLine(strings.TrimPrefix(effect, "ignored: ")))
	}

	if !strings.Contains(effect, " (by ") {
		return errors.New("you hold this claim: close it without --for")
	}

	return nil
}

// closeRequest closes the request item, by its requester or its holder.
func closeRequest(item *WorkItem, e event.Event, outcome string) string {
	requester := PostedBy(e) == item.ByID
	holder := item.State == WorkClaimed && PostedBy(e) == item.HoldID
	switch {
	case item.State == WorkClosed:
		return "ignored: already closed"
	case !requester && !holder:
		return "ignored: only the requester or the holder can close the request"
	case outcome == OutcomeHandedOver:
		return "ignored: hand work over by closing the claim, not the request"
	case outcome == OutcomeDropped && !requester:
		return "ignored: only the requester can withdraw the request; to give the work back, close your claim as handed_over or dropped"
	}

	if outcome == OutcomeDropped {
		outcome = "withdrawn"
	}

	item.clearMarks()
	item.State, item.Outcome = WorkClosed, outcome
	return "closed: " + outcome
}

// PostText is a post's text and, for a close, its outcome.
func PostText(e event.Event) (text, outcome string) {
	var m map[string]any
	_ = json.Unmarshal(e.Content, &m)
	text, _ = m["text"].(string)
	outcome, _ = m["outcome"].(string)
	return text, outcome
}

// postStage is the stage a request, a claim or a move names, if any, and
// the project whose stage it is. The client refuses a value that is not a
// key or an id (CheckWork), but a row written another way can hold any text,
// and this text is shown to agents: such a row names no stage here.
func postStage(e event.Event) (stage, project string) {
	var m map[string]any
	_ = json.Unmarshal(e.Content, &m)
	stage, _ = m["stage"].(string)
	project, _ = m["project"].(string)
	stage, project = strings.TrimSpace(stage), strings.TrimSpace(project)
	if !validStage(stage) || (project != "" && !projectID.MatchString(project)) {
		return "", ""
	}

	return stage, project
}

// validStage says s can be a stage's key.
func validStage(s string) bool { return len(s) <= MaxStage && stageKey.MatchString(s) }

// projectID is the shape of a statefs.ai project id.
var projectID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// MaxStage bounds a stage key.
const MaxStage = 40

// stageKey is the shape of a stage: the project stage's key (statefs.ai
// project_stages.key), such as build or review,
// not its display name. The board folds an unknown key into proposed and
// flags it; parley only refuses what cannot be a key at all.
var stageKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// postSubject is the subject an unprompted claim names, if it named one, on
// one plain line: a character that ends a line, controls a terminal or is not
// visible becomes a space.
func postSubject(e event.Event) string {
	var m map[string]any
	_ = json.Unmarshal(e.Content, &m)
	subject, _ := m["subject"].(string)
	subject = strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}

		return r
	}, subject)
	return strings.Join(strings.Fields(subject), " ")
}

// CheckWork refuses a work post that would not mean what its author thinks.
// actor is the posting identity. Every refusal says what to do instead.
//
// A second claim on a subject somebody holds is not refused here. Subjects
// are matched as text, so two claims can share one and still be different
// work; the append is advisory. The fold decides which claim holds, and the
// poster is told after the append (see ClaimOutcome), which is also the only
// place that sees a claim another host's cache had not yet folded.
func CheckWork(l *WorkLog, kind event.Kind, actor, session, participant, replyTo, outcome, subject, stage, project string, gate MoveGate) error {
	if kind != event.KindPostClose && outcome != "" {
		return errors.New("an outcome belongs on a close")
	}

	if stage != "" && kind != event.KindPostRequest && kind != event.KindPostClaim && kind != event.KindPostMove {
		return errors.New("a stage belongs on a request, a claim or a move")
	}

	if len(stage) > MaxStage {
		return fmt.Errorf("a stage is the stage's key, such as build or review, at most %d characters", MaxStage)
	}

	if stage != "" && !stageKey.MatchString(stage) {
		return fmt.Errorf("a stage is the stage's key, such as build or review: lower case letters, digits, _ and -, not %q", stage)
	}

	if project != "" && stage == "" {
		return errors.New("a project goes with a stage: add --stage <key>, or leave --project off")
	}

	if project != "" && !projectID.MatchString(project) {
		return fmt.Errorf("a project is a project id, not %q", project)
	}

	if subject != "" && (kind != event.KindPostClaim || replyTo != "") {
		return errors.New("a subject names work nobody requested: it belongs on a claim with no reply, which is how you say what you are starting")
	}

	switch kind {
	case event.KindPostClaim, event.KindPostMove, event.KindPostClose:
		if err := l.unproven(replyTo); err != nil {
			return err
		}
	}

	switch kind {
	case event.KindPostClaim:
		if replyTo == "" {
			if len(subject) > MaxSubject {
				return fmt.Errorf("a subject names a path, a branch or a PR, at most %d characters: put the description in the text", MaxSubject)
			}

			return nil // unprompted work
		}

		item := l.Items[replyTo]
		if item == nil {
			if _, isWorkPost := l.Effects[replyTo]; isWorkPost {
				return errors.New("that is a claim or a close, not open work: reply with a comment to coordinate with whoever holds it")
			}

			return errors.New("only a request, a question or handed-over work can be claimed: to start work nobody requested, post a claim with no reply")
		}

		switch item.State {
		case WorkClaimed:
			return fmt.Errorf("already claimed by %s at @%d: reply with a comment to coordinate, or ask them to close it as handed_over", HolderLabel(item), item.ClaimAt)
		case WorkClosed:
			if item.Kind == event.KindPostQuestion {
				if item.Outcome == "answered" {
					return fmt.Errorf("%s already answered that question: reply with a comment if there is more to say", HolderLabel(item))
				}

				return fmt.Errorf("%s took that question and closed it (%s): post it again if it still needs an answer", HolderLabel(item), WorkField(item.Outcome, posttext.MaxFieldRunes))
			}

			return fmt.Errorf("that work is closed (%s): post a new request if there is more to do", WorkField(item.Outcome, posttext.MaxFieldRunes))
		}
	case event.KindPostMove:
		if replyTo == "" {
			return errors.New("a move replies to your claim: --reply-to <your claim's event id> --stage <next>")
		}

		if effect := l.Clone().Move(event.Event{ParentID: replyTo, Identity: actor}, stage, project, 0); strings.HasPrefix(effect, "ignored: ") {
			why := strings.TrimPrefix(effect, "ignored: ")
			if e := l.Effects[replyTo]; strings.HasPrefix(e, "lost: ") {
				why = "that claim never held the work (" + strings.TrimPrefix(e, "lost: ") + "), so there is nothing to move"
			}

			return errors.New(posttext.PlainLine(why))
		}

		if err := otherSession(l, replyTo, session, participant, "move"); err != nil {
			return err
		}

		if item := l.Items[l.Claims[replyTo]]; item != nil {
			if why := GateRefusal(item, gate); why != "" {
				return errors.New(why)
			}
		}
	case event.KindPostClose:
		if replyTo == "" {
			return errors.New("a close replies to your claim (or to your request)")
		}

		if !validOutcome(outcome) {
			return fmt.Errorf("a close needs an outcome: %s, %s or %s", OutcomeResolved, OutcomeHandedOver, OutcomeDropped)
		}

		// The fold lets the holder of a claim that an admin ended decide the
		// result. A new close is not such a case: the holder sees the board.
		if item := l.Items[l.Claims[replyTo]]; item != nil && item.Ended != nil && item.Ended.ClaimID == replyTo && (item.State != WorkOpen || item.ID != replyTo) {
			return errors.New("that claim no longer holds the work: a channel owner or tenant admin closed it for its holder")
		}

		if effect := l.Clone().Close(event.Event{ParentID: replyTo, Identity: actor}, outcome); strings.HasPrefix(effect, "ignored: ") {
			why := strings.TrimPrefix(effect, "ignored: ")
			if e := l.Effects[replyTo]; strings.HasPrefix(e, "lost: ") {
				why = "that claim never held the work (" + strings.TrimPrefix(e, "lost: ") + "), so there is nothing to close"
			}

			return errors.New(posttext.PlainLine(why))
		}

		if err := otherSession(l, replyTo, session, participant, "close"); err != nil {
			return err
		}

		if err := closeOfHeldRequest(l, replyTo, actor, session, participant); err != nil {
			return err
		}
	}

	return nil
}

// otherSession refuses a move or a close of a claim by another session of
// the holder's identity: one identity has many participants, and each holds
// its own work. A session that differs from the holder's, with a name that
// differs too, is another participant. A claim from before sessions and
// names, or a resumed session with the same name, keeps the identity's rule.
//
// This is the check before a write, not the fold: an older client or a
// direct write can still do it, and the board that statefs.ai folds stays
// the same as parley's.
func otherSession(l *WorkLog, replyTo, session, participant, verb string) error {
	item := l.Items[l.Claims[replyTo]]
	if item == nil || item.ClaimID != replyTo || item.State != WorkClaimed {
		return nil
	}

	if differs(session, item.HoldSn) && differs(participant, item.HoldPt) {
		return fmt.Errorf("that claim is held by %s in another session: only that session can %s it. Reply with a comment to coordinate, or ask it to close the claim as handed_over", HolderLabel(item), verb)
	}

	return nil
}

// closeOfHeldRequest refuses the close of a request while another session
// of the holder's identity holds its claim: closing the request would end
// that session's work. The session or the name that wrote the request may
// still close it, but only on a positive match: a side that the request
// does not carry (a terminal, a script, a gateway, or a fold before 0.9.3)
// proves nothing. Another identity keeps the rules for its own request.
func closeOfHeldRequest(l *WorkLog, replyTo, actor, session, participant string) error {
	item := l.Items[replyTo]
	if item == nil || item.State != WorkClaimed || item.ClaimID == "" || actor != item.HoldID {
		return nil
	}

	holder := differs(session, item.HoldSn) && differs(participant, item.HoldPt)
	writer := sameValue(session, item.BySn) || sameValue(participant, item.ByPt)
	if holder && !writer {
		return fmt.Errorf("that request is claimed by %s in another session: closing it would end that work. Reply to the claim with a comment to coordinate, or ask that session to close its claim", HolderLabel(item))
	}

	return nil
}

// sameValue says two client-written values are both present and the same
// once trimmed and case-folded: the positive match that differs is not.
func sameValue(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	return a != "" && b != "" && strings.EqualFold(a, b)
}

// clone copies the log deeply enough to try a close on it.
func (l *WorkLog) Clone() *WorkLog {
	c := NewWorkLog()
	c.Next = l.Next
	for id, item := range l.Items {
		cp := *item
		c.Items[id] = &cp
	}

	for k, v := range l.Claims {
		c.Claims[k] = v
	}

	c.Order = append(c.Order, l.Order...)
	c.Authors = l.Authors
	c.Unread = l.Unread
	c.Admins, c.AdminsRead, c.AdminLookup = l.Admins, l.AdminsRead, l.AdminLookup
	return c
}

// WorkMark is what delivery shows beside a work post: what it did and where
// its item stands now.
func WorkMark(l *WorkLog, e event.Event) string {
	if l == nil {
		return ""
	}

	if e.Kind == event.KindPostAnswer {
		if item := l.Items[e.ParentID]; item != nil && item.Kind == event.KindPostQuestion {
			return " [answers @" + fmt.Sprint(item.Pos) + "]"
		}
	}

	effect := l.Effects[e.ID]
	switch e.Kind {
	case event.KindPostRequest, event.KindPostQuestion:
		return ItemMark(l.Items[e.ID])
	case event.KindPostClaim:
		if itemID, ok := l.Claims[e.ID]; ok {
			if item := l.Items[itemID]; item != nil && item.ClaimID == e.ID {
				return ItemMark(item)
			}

			return " [claim no longer holds the work]"
		}

		if effect != "" {
			return " [claim " + effect + "]"
		}
	case event.KindPostClose:
		if effect != "" {
			return " [close " + effect + "]"
		}
	case event.KindPostAssessment:
		if effect != "" {
			return " [" + effect + "]"
		}
	case event.KindPostMove:
		if effect != "" {
			return " [move " + effect + "]"
		}
	}

	return ""
}

func ItemMark(item *WorkItem) string {
	if item == nil {
		return ""
	}

	if item.Kind == event.KindPostQuestion {
		switch {
		case item.State == WorkOpen:
			return " [question: unanswered, unclaimed]"
		case item.State == WorkClaimed:
			return fmt.Sprintf(" [question: claimed by %s at @%d]", item.Holder, item.ClaimAt)
		case item.Outcome == "answered":
			return " [question: answered by " + item.Holder + "]"
		default:
			// A claim closed without an answer: taken and let go, not answered.
			return " [question: " + item.Holder + " closed their claim (" + item.Outcome + "), still unanswered]"
		}
	}

	at := ""
	if item.Stage != "" {
		at = ", at " + item.Stage
	}

	switch item.State {
	case WorkOpen:
		return " [work: open, unclaimed" + at + "]"
	case WorkClaimed:
		return fmt.Sprintf(" [work: claimed by %s at @%d%s]", item.Holder, item.ClaimAt, at)
	default:
		return " [work: closed, " + item.Outcome + at + "]"
	}
}

// IsWork reports whether a kind is part of the work protocol.
func IsWork(k event.Kind) bool {
	return k == event.KindPostRequest || k == event.KindPostClaim || k == event.KindPostClose || k == event.KindPostMove
}

// Folded reports whether a kind changes the fold: the work protocol, plus
// questions and the answers that end them.
func Folded(k event.Kind) bool {
	return IsWork(k) || k == event.KindPostQuestion || k == event.KindPostAnswer || k == event.KindPostAssessment
}

// ClaimOutcome says, after a claim was appended, whether it holds the work.
func ClaimOutcome(l *WorkLog, claimID string) string {
	if itemID, ok := l.Claims[claimID]; ok {
		if item := l.Items[itemID]; item != nil && item.ClaimID == claimID {
			return ""
		}
	}

	if e := l.Effects[claimID]; strings.HasPrefix(e, "lost: ") {
		note := "your claim does not hold: " + strings.TrimPrefix(e, "lost: ") + "; no close is needed"
		if strings.Contains(e, "same subject") {
			note += ". If the work differs, reply with a comment to say how; if it is the same, coordinate with the holder"
		}

		return posttext.PlainLine(note)
	}

	return ""
}

// MaxRefused bounds the reason a refused close for the holder shows.
const MaxRefused = 160

// IsChannelAdmin says name is in a set channelAdmins answered.
func IsChannelAdmin(names []string, name string) bool {
	_, ok := slices.BinarySearch(names, strings.TrimSpace(name))
	return ok && strings.TrimSpace(name) != ""
}

// WorkField makes a value that a client chose (a handle, an outcome, a label)
// safe for the line of a work item: posttext.PlainLine's rules, at most max characters
// (0: no cap), and no " · ", which separates the parts of that line. The fold
// keeps values as they were written, so each print site cleans them, also the
// values of a fold that an earlier parley saved.
func WorkField(s string, max int) string {
	return posttext.CleanMax(strings.ReplaceAll(s, "·", "-"), max)
}
