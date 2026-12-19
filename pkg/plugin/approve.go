package plugin

// approve.go is `parley approve check`: the check that an agent must make
// before it acts on an approval from Slack (SPEC-0006 A3, SPEC-0007 §3).
//
// Layers:
//   - judgeApproval is a pure function. It gets all rows of a channel, with
//     their positions, and says what the rows prove. It writes nothing.
//   - CheckApproval reads the rows of a channel and prints one line.
//
// Only exit 0 is a yes. Every other exit means: do not act.
//
//	0  a true answer from the gateway says yes
//	1  a true answer from the gateway says no
//	2  no true answer (the line says why)
//
// A person who cannot sign in, or a directory that cannot be reached, is an
// error of the command (exit 3 and 4, as in the other commands).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/naming"
	"github.com/quantumwake/parley/pkg/store"
)

// The exits of `parley approve check`.
const (
	ApproveYes     = 0
	ApproveNo      = 1
	ApproveNoProof = 2
)

// NeedsWords are the permissions that a question can need, above a usual
// approval. The kind of the question names it: post.ask_merge needs merge.
var NeedsWords = []string{"merge", "release", "delete"}

// ValidNeeds says whether word is one of NeedsWords, exactly.
func ValidNeeds(word string) bool {
	for _, w := range NeedsWords {
		if word == w {
			return true
		}
	}

	return false
}

// Approval is what the rows of a channel prove about one question.
type Approval struct {
	Exit int    // ApproveYes, ApproveNo or ApproveNoProof
	Line string // one short line that says why; safe to print
}

// approvalRow is one row of a channel with its position.
type approvalRow struct {
	Pos int64
	E   event.Event
}

func noProof(why string) Approval {
	return Approval{Exit: ApproveNoProof, Line: "no proof, do not act: " + why}
}

// positionText is what a position looks like in a stored value: a whole
// number, written as a JSON number or as text (statefs gives the value of a
// sealed row as text).
var positionText = regexp.MustCompile(`^(0|[1-9][0-9]{0,14})$`)

// contentMap is the object of a row's content. The member's read path can
// give the object as text that holds JSON, and so a nested object too.
func contentMap(raw json.RawMessage) map[string]json.RawMessage {
	return objectOf(raw)
}

// objectOf reads a JSON object, or a JSON string that holds one.
func objectOf(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil && m != nil {
		return m
	}

	var text string
	if json.Unmarshal(raw, &text) != nil {
		return nil
	}

	if json.Unmarshal([]byte(text), &m) != nil {
		return nil
	}

	return m
}

// textOf reads a JSON string. ok is false for any other type.
func textOf(raw json.RawMessage) (s string, ok bool) {
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}

	return s, true
}

// positionOf reads a position: a whole number, or the text of one.
func positionOf(raw json.RawMessage) (int64, bool) {
	text, ok := textOf(raw)
	if !ok {
		text = strings.TrimSpace(string(raw))
	}

	if !positionText.MatchString(text) {
		return 0, false
	}

	var n int64
	_, err := fmt.Sscanf(text, "%d", &n)
	return n, err == nil
}

// present says whether a field has a value that means something: not null,
// not an empty text, not an empty list (also as text).
func present(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" || s == "[]" || s == `""` {
		return false
	}

	text, ok := textOf(raw)
	if !ok {
		return true
	}

	text = strings.TrimSpace(text)
	return text != "" && text != "[]" && text != "null"
}

// keyProblem says why the keys of a JSON object cannot be trusted, or "".
// A key must stand once, and no key may look like "needs" and not be exactly
// "needs" ("Needs", "needs ", "needſ"). The object can be given as text that
// holds JSON. The keys are read from the raw text, with a map and a decoder,
// never with a struct: encoding/json matches the keys of a struct without
// regard to letter case.
func keyProblem(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}

	if text, ok := textOf(raw); ok {
		raw = json.RawMessage(text)
	}

	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}

	seen := map[string]bool{}
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok {
			return "has JSON that parley cannot read"
		}

		if seen[key] {
			return "has a key twice"
		}

		seen[key] = true
		if key != "needs" && looksLike(key, "needs") {
			return "has a key that looks like needs and is not"
		}

		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return "has JSON that parley cannot read"
		}
	}

	return ""
}

// looksLike says whether a key is word with another letter case, with
// spaces, or with invisible characters.
func looksLike(key, word string) bool {
	var b strings.Builder
	for _, r := range key {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}

		b.WriteRune(r)
	}

	return strings.EqualFold(b.String(), word) || strings.EqualFold(strings.TrimSpace(key), word)
}

// needsOf reads the needs of a row: "" when it has none. ok is false when
// it has a value that is not one of NeedsWords.
func needsOf(m map[string]json.RawMessage) (word string, ok bool) {
	raw, has := m["needs"]
	if !has || !present(raw) {
		return "", true
	}

	word, isText := textOf(raw)
	if !isText || !ValidNeeds(word) {
		return "", false
	}

	return word, true
}

// shownWho is the name of the person who decided, for the line. It is the
// name that the gateway wrote, and it is printed only when it is a plain
// member name.
func shownWho(slack map[string]json.RawMessage) string {
	member, _ := textOf(slack["member"])
	if !shownMemberRe.MatchString(member) {
		return "a member"
	}

	return member
}

// judgeApproval says what the rows prove about question qid.
//
// The question is the first row with the id. Its position is where the
// answer must point. Only answers with the gateway's stamp count: `_by` is
// the pinned gateway member, `_act` is empty (both read by their exact key),
// and the answer says it is for this question. Any other row is ignored, so
// a false answer that comes first changes nothing.
func judgeApproval(rows []approvalRow, qid, needs string, c approvalWho) Approval {
	v, _, _ := judgeApprovalRows(rows, qid, needs, c)
	return v
}

// judgeApprovalRows is judgeApproval, with the question and the answer that
// it judged (nil when it found none). The approval gate reads the action and
// the time of the decision from them (gateevidence.go).
func judgeApprovalRows(rows []approvalRow, qid, needs string, c approvalWho) (Approval, *approvalRow, *approvalRow) {
	v, answer := judgeRows(rows, qid, needs, c)
	question := firstRowWithID(rows, qid)
	if v.Exit != ApproveYes {
		return v, question, answer
	}

	// A row that will not decode is counted in the positions and skipped.
	//   - Before the question it has no other effect. If the gateway had read
	//     it as the question (it could have the same id), the position in the
	//     answer would not be the position of the question that parley found,
	//     and the check would already be exit 2.
	//   - After the question it could be a second answer of the gateway, a
	//     refusal or a revocation. A yes is not possible then. A new question
	//     stands after the bad row, so asking again always helps.
	for _, pos := range c.Unreadable {
		if question != nil && pos > question.Pos {
			return noProof(fmt.Sprintf("a row after the question cannot be read (position %d); ask again", pos)), question, answer
		}
	}

	return v, question, answer
}

// approvalWho is who asks, and what the check knows around the rows.
type approvalWho struct {
	Slug       string  // the organization's slug, from the pin
	Gateway    Gateway // the pinned gateway
	Me         string  // the identity that runs the check ("" when it is not known)
	Session    string  // the session that runs the check
	Now        time.Time
	Unreadable []int64 // positions of rows that did not decode
}

// sameSeat says whether a stored `_by` is this seat: the username of the
// directory, byte for byte. "dana" and "acme.dana" can be two members of one
// organization (a seat made in a self-service organization has the slug in
// front, one made by the operator has the bare name), so nothing is added or
// removed. An empty name is not a seat.
func sameSeat(by, me string) bool {
	return by != "" && me != "" && by == me
}

// judgeRows judges the rows, and answers the gateway's first answer that it
// judged (nil when there is none).
func judgeRows(rows []approvalRow, qid, needs string, c approvalWho) (Approval, *approvalRow) {
	question, qNeeds, v := judgeQuestion(rows, qid, needs, c)
	if question == nil {
		return v, nil
	}

	stamped, others := stampedAnswers(rows, question, qid, c.Gateway)
	if len(stamped) == 0 {
		return noProof(fmt.Sprintf("no answer with the gateway's stamp (%d without it ignored)", others)), nil
	}

	var verdicts []Approval
	for _, a := range stamped {
		verdicts = append(verdicts, judgeAnswer(a, *question, qNeeds, c.Now))
	}

	// A revocation wins, whatever the order of the rows (statefs-slack
	// SPEC-0010 §4).
	for i, v := range verdicts {
		if v.Exit == ApproveNo && strings.HasPrefix(v.Line, "revoked:") {
			return v, &stamped[i]
		}
	}

	first := verdicts[0]
	for _, v := range verdicts[1:] {
		if v.Exit != first.Exit {
			return noProof("the gateway's answers do not agree"), &stamped[0]
		}
	}

	if asked := question.E.SessionID; first.Exit != ApproveNoProof && asked != c.Session {
		first.Line += " Asked by another session: " + cleanField(shortSession(asked)) + "."
	}

	return first, &stamped[0]
}

// judgeQuestion finds and checks the question. It answers nil and why not
// when there is no question that an answer can approve.
func judgeQuestion(rows []approvalRow, qid, needs string, c approvalWho) (*approvalRow, string, Approval) {
	slug, gw := c.Slug, c.Gateway
	if needs != "" && !ValidNeeds(needs) {
		return nil, "", noProof("--needs is merge, release or delete")
	}

	if gw.Name == "" || !isGatewayCandidate(slug, gw.Name) {
		return nil, "", noProof("no Slack gateway is pinned; run `parley join` for this channel")
	}

	if gw.Changed {
		return nil, "", noProof("the Slack gateway member changed; ask your user to run `parley gateway confirm` in a terminal")
	}

	question := firstRowWithID(rows, qid)
	if question == nil {
		return nil, "", noProof("no row with this id in the channel")
	}

	if question.E.Kind != event.KindPostQuestion && !question.E.Kind.IsAsk() {
		return nil, "", noProof("the first row with this id is not a question to a person")
	}

	if c.Me == "" {
		return nil, "", noProof("parley does not know which identity runs this check")
	}

	if !sameSeat(question.E.By, c.Me) {
		return nil, "", noProof("the question was written by " + cleanField(question.E.By) + " and this check runs as " + cleanField(c.Me))
	}

	if why := keyProblem(question.E.Content); why != "" {
		return nil, "", noProof("the question " + why)
	}

	qc := contentMap(question.E.Content)
	if present(qc["choices"]) {
		return nil, "", noProof("the question has choices; parley does not check those yet")
	}

	qNeeds, ok := questionNeeds(question.E.Kind, qc)
	if !ok {
		return nil, "", noProof("the question has a needs that parley does not know, or that does not agree with its kind")
	}

	if qNeeds != needs {
		return nil, "", noProof(needsReason(qNeeds, needs))
	}

	return question, qNeeds, Approval{}
}

// questionNeeds is the permission that a question needs: the word in its kind
// (post.ask_merge: merge), or content.needs of an older post.question. ok is
// false when the question says two different things.
func questionNeeds(k event.Kind, content map[string]json.RawMessage) (string, bool) {
	said, ok := needsOf(content)
	if !k.IsAsk() {
		return said, ok
	}

	word := strings.TrimPrefix(string(k), "post.ask_")
	if word == "approval" {
		word = ""
	}

	return word, ok && (said == "" || said == word)
}

// needsReason says what does not match between the question and the flag.
func needsReason(question, flag string) string {
	switch {
	case question != "" && flag == "":
		return "the question needs " + question + "; use --needs " + question
	case question == "":
		return "the question does not have needs " + flag
	default:
		return "the question needs " + question + ", not " + flag
	}
}

// firstRowWithID is the first row with this id, or nil.
func firstRowWithID(rows []approvalRow, id string) *approvalRow {
	for i := range rows {
		if rows[i].E.ID == id {
			return &rows[i]
		}
	}

	return nil
}

// stampedAnswers are the answers to the question that carry the gateway's
// stamp, and how many other answers there are.
func stampedAnswers(rows []approvalRow, question *approvalRow, qid string, gw Gateway) (stamped []approvalRow, others int) {
	for _, r := range rows {
		e := r.E
		if r.Pos <= question.Pos || (e.Kind != event.KindPostAnswer && e.Kind != event.KindPostDecision) || e.ReplyTo != qid {
			continue
		}

		slack := objectOf(contentMap(e.Content)["slack"])
		said, _ := textOf(slack["question"])
		if e.By != gw.Name || e.Act != "" || slack == nil || said != qid {
			others++
			continue
		}

		stamped = append(stamped, r)
	}

	return stamped, others
}

// judgeAnswer judges one answer that has the gateway's stamp.
func judgeAnswer(a, question approvalRow, qNeeds string, now time.Time) Approval {
	content := contentMap(a.E.Content)
	slack := objectOf(content["slack"])

	if why := keyProblem(a.E.Content); why != "" {
		return noProof("the answer " + why)
	}

	if why := keyProblem(content["slack"]); why != "" {
		return noProof("the answer " + why)
	}

	// The answer is for the one who asked: the session of the question. The
	// stamp and the position are not enough alone: a decision from another
	// channel can land on a question that has the same id.
	if question.E.SessionID == "" || a.E.To != question.E.SessionID {
		return noProof("the answer is not to the session that asked")
	}

	position, ok := positionOf(slack["position"])
	if !ok {
		return noProof("the answer has no position (an old gateway)")
	}

	if position != question.Pos {
		return noProof("the answer is for another row, not the first row with this id")
	}

	if reason := staleAnswer(a.E, now); reason != "" {
		return noProof(reason)
	}

	decision, _ := textOf(slack["decision"])
	if decision == "chosen" || present(slack["choice"]) {
		return noProof("the answer chose a choice; parley does not check those yet")
	}

	if why := answerNeeds(a.E.Kind, question.E.Kind, qNeeds, slack); why != "" {
		return noProof(why)
	}

	who := shownWho(slack)
	label := cleanField(question.E.ID)
	if decision == "revoked" {
		return Approval{Exit: ApproveNo, Line: "revoked: " + who + " revoked the approval of " + label + needsSuffix(qNeeds) + ". Do not act."}
	}

	switch decision {
	case "approved":
		if why := answerAction(contentMap(question.E.Content), slack); why != "" {
			return noProof(why)
		}

		return Approval{Exit: ApproveYes, Line: "approved: " + who + " approved " + label + needsSuffix(qNeeds) + "."}
	case "refused":
		return Approval{Exit: ApproveNo, Line: "refused: " + who + " refused " + label + needsSuffix(qNeeds) + reasonSuffix(slack) + ". Do not act."}
	}

	return noProof("the answer is not approved or refused")
}

// answerNeeds says why an answer is not for the permission of the question,
// or "". A post.decision names the kind of the question; an older post.answer
// names the needs. A decision that has both must agree on both, and the
// needs of an older question must stand in the decision too: its kind does not
// say it.
func answerNeeds(answer, question event.Kind, qNeeds string, slack map[string]json.RawMessage) string {
	said, ok := needsOf(slack)
	if answer != event.KindPostDecision {
		if !ok || said != qNeeds {
			return "the answer does not have the needs of the question"
		}

		return ""
	}

	kind, _ := textOf(slack["question_kind"])
	if kind != string(question) {
		return "the decision is for another kind of question"
	}

	if !ok || (said != qNeeds && (said != "" || !question.IsAsk())) {
		return "the decision does not have the needs of the question"
	}

	return ""
}

// answerAction says why a decision is not for the action of the question,
// or "". A question with an action is approved only by a decision that
// carries the same action (statefs-slack SPEC-0010 §3).
func answerAction(question, slack map[string]json.RawMessage) string {
	raw, has := question["action"]
	if !has {
		return ""
	}

	asked, err := gate.ParseAction(raw)
	if err != nil {
		return "the question's action cannot be read: " + err.Error()
	}

	decided, err := gate.ParseAction(slack["action"])
	if err != nil || !decided.Equal(asked) {
		return "the decision does not carry the action of the question"
	}

	return ""
}

// reasonSuffix is the reason of a refusal, cleaned, or "".
func reasonSuffix(slack map[string]json.RawMessage) string {
	reason, _ := textOf(slack["reason"])
	if reason = cleanMax(reason, 300); reason == "" {
		return ""
	}

	return " (reason: " + reason + ")"
}

func needsSuffix(needs string) string {
	if needs == "" {
		return ""
	}

	return " (needs " + needs + ")"
}

// staleAnswer says why an answer is too old, or from the future. "" is fine.
func staleAnswer(e event.Event, now time.Time) string {
	if e.TimeGuessed || e.TSMs <= 0 {
		return "the answer has no time"
	}

	age := now.Sub(time.UnixMilli(e.TSMs))
	switch {
	case age < -slackClockSkew:
		return "the answer is from the future"
	case age > slackRightMaxAge:
		return "the answer is older than 24 hours; ask again"
	}

	return ""
}

// collectApprovalRows reads a scan into rows with their positions. A row
// that will not decode is skipped, as in the other scans, and counted in the
// position; its position is answered, so the check can refuse a yes.
func collectApprovalRows(seq iter.Seq2[event.Event, error]) (rows []approvalRow, unreadable []int64, err error) {
	var pos int64
	for e, err := range seq {
		if errors.Is(err, event.ErrBadRow) {
			unreadable = append(unreadable, pos)
			pos++
			continue
		}

		if err != nil {
			return rows, unreadable, err
		}

		rows = append(rows, approvalRow{Pos: pos, E: e})
		pos++
	}

	return rows, unreadable, nil
}

// channelNamed is the id of the one channel with this name. Two channels
// that have one name are not guessed between: the ids are answered. ok is
// false then.
func channelNamed(ctx context.Context, env Env, st store.Store, name string) (id string, others []string, err error) {
	if looksLikeID(name) {
		return name, nil, nil
	}

	metas, err := st.Find(ctx, store.Scope{"kind": "conversation", "mode": string(naming.ModeShared), "name": name}, 20)
	if err != nil {
		return "", nil, err
	}

	var ids []string
	for _, m := range metas {
		if strings.EqualFold(m.DisplayName, name) && !slices.Contains(ids, m.ID) {
			ids = append(ids, m.ID)
		}
	}

	switch len(ids) {
	case 0:
		id, err = resolveShared(ctx, env, st, name)
		return id, nil, err
	case 1:
		return ids[0], nil, nil
	}

	return "", ids, nil
}

// approvalStore opens the store for a check. A test replaces it.
var approvalStore = StoreFromEnv

// CheckApproval reads channel and prints one line that says what the rows
// prove about question qid. It writes nothing to the channel. It answers the
// exit code of `parley approve check`: 0 only when the rows prove a yes. An
// error is for a channel that cannot be read; the exit is never 0 then.
func CheckApproval(ctx context.Context, env Env, channel, qid, needs string, w io.Writer) (int, error) {
	v, _, _, _, err := readApproval(ctx, env, channel, qid, needs)
	if err != nil {
		return ApproveNoProof, err
	}

	return say(w, v)
}

// readApproval reads the rows of a channel and judges question qid. It
// answers the verdict, the question and the answer it judged, and whether
// the channel holds a record that the approval was used.
func readApproval(ctx context.Context, env Env, channel, qid, needs string) (Approval, *approvalRow, *approvalRow, bool, error) {
	st, err := approvalStore(env)
	if err != nil {
		return Approval{}, nil, nil, false, err
	}

	id, same, err := channelNamed(ctx, env, st, channel)
	if err != nil {
		return Approval{}, nil, nil, false, err
	}

	if len(same) > 0 {
		ids := make([]string, len(same))
		for i, s := range same {
			ids[i] = cleanField(s)
		}

		return noProof(fmt.Sprint(len(ids)) + " channels have this name (" + strings.Join(ids, ", ") + "); use the id of one with --channel"), nil, nil, false, nil
	}

	// The head is read first. The statefs client ends a scan with no error
	// when a page is empty before the head, so a refusal after that page
	// would be missing and the check would say yes. Fewer rows than the head
	// is no proof.
	head, err := st.Head(ctx, id)
	if err != nil {
		return Approval{}, nil, nil, false, err
	}

	rows, bad, err := collectApprovalRows(conversation.Attach(st, id).Scan(ctx, store.Position(0), 0))
	if err != nil {
		return Approval{}, nil, nil, false, err
	}

	if got := int64(len(rows) + len(bad)); got < int64(head) {
		return noProof(fmt.Sprintf("parley read %d rows, the channel has %d; read again", got, int64(head))), nil, nil, false, nil
	}

	slug, gw := pinnedGateway(env)
	v, q, a := judgeApprovalRows(rows, qid, needs, approvalWho{Slug: slug, Gateway: gw, Me: authorOf(env), Session: env.Session, Now: judgeNow(), Unreadable: bad})
	return v, q, a, usedRecord(rows, q, qid), nil
}

// usedRecord says whether a row after the question records that the
// approval of qid was used (content.used_approval, written by the gate).
// Anyone can write such a row; it can only take an approval away.
func usedRecord(rows []approvalRow, question *approvalRow, qid string) bool {
	if question == nil {
		return false
	}

	for _, r := range rows {
		said, _ := textOf(contentMap(r.E.Content)["used_approval"])
		if r.Pos > question.Pos && said == qid {
			return true
		}
	}

	return false
}

// say prints the line of a verdict, and answers its exit. A line that cannot
// be written is no proof: the caller must be able to read why.
func say(w io.Writer, v Approval) (int, error) {
	if _, err := fmt.Fprintln(w, v.Line); err != nil {
		return ApproveNoProof, err
	}

	return v.Exit, nil
}
