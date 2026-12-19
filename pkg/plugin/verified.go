package plugin

// verified.go judges one post that says it comes from Slack.
//
// A Slack gateway copies Slack messages into a channel. Each message it
// writes says who wrote it in Slack (content.slack.member) and what that
// person may do (content.slack.right: talk or instruct). Any seat can
// write the same words in a post. Only the gateway's own seat has the
// gateway's writer stamp: the member server removes a `_by` or `_act`
// that a client sends, and sets `_by` itself.
//
// So parley shows a right only when the row has the exact gateway stamp.
// Everything here is a pure function of the row, the organization slug,
// the gateway name and a clock. Nothing that the author of a post controls
// can make the mark: the mark comes from the SlackVerdict, in one place
// (SlackVerdict.Mark), and formatPost keeps every other part of the header free
// of the characters that a mark is made of.

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/quantumwake/parley/pkg/event"
)

// Standing is how far parley trusts the Slack claim of a post.
type Standing string

const (
	// StandingNone: the post makes no Slack claim that parley judges.
	// It is shown as it always was, with no mark.
	StandingNone Standing = ""
	// StandingVerified: the gateway wrote it, and it carries a right.
	StandingVerified Standing = "verified"
	// StandingNotVerified: the post says it comes from Slack, and it has
	// not the gateway's stamp (or it breaks a rule of the gateway's rows).
	StandingNotVerified Standing = "not-verified"
	// StandingUnchecked: the post says it comes from Slack, and parley has
	// no pinned gateway name to check the writer against.
	StandingUnchecked Standing = "unchecked"
)

// Rights a gateway row may carry.
const (
	RightTalk     = "talk"
	RightInstruct = "instruct"
)

const (
	// slackRightMaxAge is how long a verified right stays. An idle agent
	// must not start work from an old message.
	slackRightMaxAge = 24 * time.Hour
	// slackClockSkew is how far in the future a post may be written.
	slackClockSkew = 5 * time.Minute
	// untilLayout is how a mark names the end of its right (UTC, to the
	// minute, rounded down). A line kept for a later prompt is judged again
	// from this time when it is shown (expireMarks).
	untilLayout = "2006-01-02 15:04Z"
)

// SlackVerdict is parley's judgement of one post.
type SlackVerdict struct {
	Standing Standing  // none, verified, not-verified or unchecked
	Right    string    // talk or instruct; only with StandingVerified
	Member   string    // the Slack member's name, safe to print; only with StandingVerified
	Until    time.Time // the right ends; only with StandingVerified
	Sig      string    // parley's own proof of this mark, for a line that is kept; only with StandingVerified
	Changed  bool      // the directory names another gateway than the pin: a person must confirm
}

// Mark is the text that is shown first in a post's line, or "" for no
// mark. A reader (an agent, a person, a screen) never sees a proof: see
// StoredMark. Everything a client writes is cleaned of square brackets
// before it is shown, so no client text can make a mark.
func (v SlackVerdict) Mark() string { return v.mark(false) }

// StoredMark is Mark with parley's proof (sig) in a verified mark. A line
// is built with it, because a line can be kept for later; checkMarks takes
// the proof out at the last moment, when the line is shown. It is the only
// place in parley that writes a mark, together with Mark.
func (v SlackVerdict) StoredMark() string { return v.mark(true) }

func (v SlackVerdict) mark(withSig bool) string {
	m := ""
	switch v.Standing {
	case StandingVerified:
		m = "[VERIFIED member " + v.Member + ", may " + v.Right + ", until " + v.Until.UTC().Format(untilLayout)
		if withSig && v.Sig != "" {
			m += ", sig " + v.Sig
		}

		m += "]"
	case StandingNotVerified:
		m = "[NOT VERIFIED: says it is from Slack]"
	case StandingUnchecked:
		m = uncheckedMark
	default:
		return ""
	}

	if v.Changed {
		m += changedNotice
	}

	return m
}

const (
	uncheckedMark = "[Slack writer not checked]"
	changedNotice = " [the Slack gateway member changed: ask your user to run `parley gateway confirm` in a terminal]"
)

// Gateway is the pinned gateway member of this organization.
type Gateway struct {
	Name    string // the member name; "" when nothing is pinned
	Changed bool   // the directory names another member now; the pin is kept
}

// gatewayCandidates are the two names the gateway member can have in an
// organization with this slug.
func gatewayCandidates(slug string) [2]string {
	return [2]string{"slack-gateway-" + slug, slug + ".slack-gateway-" + slug}
}

// isGatewayCandidate says whether name is one of the two possible names.
func isGatewayCandidate(slug, name string) bool {
	if slug == "" || name == "" {
		return false
	}

	c := gatewayCandidates(slug)
	return name == c[0] || name == c[1]
}

// maxMemberLen is the longest member name. It is the directory's own limit
// for a username (statefs, maxUsernameLen): in an organization that an
// account made, a username is the organization's slug, a dot and a name.
const maxMemberLen = 192

// shownMemberRe is what a member name may look like on screen. It is the
// directory's own rule for a member name, so a gateway row never fails it.
var shownMemberRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.@-]{0,` + strconv.Itoa(maxMemberLen-1) + `}$`)

// slackClaim is what a post says about Slack.
type slackClaim struct {
	claims   bool   // content.slack is there, or the tag slack, or participant or identity starts with "slack:"
	member   string // content.slack.member, when a string
	right    string // content.slack.right, when a string
	hasRight bool   // content.slack.right is there, of any type
	hasMem   bool   // content.slack.member is there, of any type
	decision bool   // content.slack.decision is there
	address  bool   // content.slack.address is a text that is not empty
}

// readSlackClaim reads the Slack words of a post.
func readSlackClaim(e event.Event) slackClaim {
	var c slackClaim
	// Only a gateway writes these two kinds, so such a row says by its kind
	// that it comes from Slack.
	c.claims = hasSlackPrefix(e.Participant) || hasSlackPrefix(e.Identity) ||
		e.Kind == event.KindPostInstruct || e.Kind == event.KindPostDecision
	for _, t := range e.Tags {
		if strings.EqualFold(strings.TrimSpace(t), "slack") {
			c.claims = true
		}
	}

	var m map[string]json.RawMessage
	if len(e.Content) == 0 || json.Unmarshal(e.Content, &m) != nil {
		return c
	}

	raw, ok := m["slack"]
	if !ok {
		return c
	}

	c.claims = true
	var s map[string]json.RawMessage
	if json.Unmarshal(raw, &s) != nil {
		// The member's read path can store a nested object as a string.
		var text string
		if json.Unmarshal(raw, &text) != nil || json.Unmarshal([]byte(text), &s) != nil {
			return c
		}
	}

	member, hasMem := s["member"]
	right, hasRight := s["right"]
	_, c.decision = s["decision"]
	address, _ := textOf(s["address"])
	c.address = strings.TrimSpace(address) != ""
	c.hasMem, c.hasRight = hasMem && !isJSONNull(member), hasRight && !isJSONNull(right)
	_ = json.Unmarshal(member, &c.member)
	_ = json.Unmarshal(right, &c.right)
	return c
}

func isJSONNull(b json.RawMessage) bool {
	return strings.TrimSpace(string(b)) == "null"
}

// hasSlackPrefix says whether a name, as it is shown, starts with "slack:"
// in any letter case. The name is cleaned first, so an invisible character
// in front of it does not hide it.
func hasSlackPrefix(s string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(cleanField(s))), "slack:")
}

// claimsSlack says whether a post says it comes from Slack. A reader asks
// this first: only such a post needs the pinned gateway name.
func claimsSlack(e event.Event) bool {
	return readSlackClaim(e).claims
}

// rightOf is the right that a row of the gateway gives, or "" for none. ok is
// false for a row that the gateway never writes.
//
//	post.instruct                           instruct
//	post.comment with content.slack.right   that right (SPEC-0007, an older gateway)
//	post.comment with a member and address  talk (SPEC-0008)
//	any other row                           none
func rightOf(k event.Kind, c slackClaim) (right string, ok bool) {
	if c.hasRight && c.right != RightTalk && c.right != RightInstruct {
		return "", false
	}

	switch k {
	case event.KindPostInstruct:
		// The kind is the right. A field that says less does not agree.
		return RightInstruct, !c.hasRight || c.right == RightInstruct
	case event.KindPostComment:
		if c.hasRight {
			return c.right, true
		}

		if c.hasMem && c.address && !c.decision {
			return RightTalk, true
		}
	}

	// A decision never carries a right.
	return "", !(c.decision && c.hasRight)
}

// JudgeSlackPost answers what parley may say of a post. slug is the slug of
// this organization, gw the pinned gateway, now the clock.
//
// A right is verified only when all of these hold:
//   - the row's `_by` is exactly the pinned gateway member of this
//     organization (`_by` is read by its exact key: see event.Event);
//   - `_act` is empty;
//   - content.slack.member is a plain member name;
//   - the row gives a right (rightOf), and has no content.slack.decision;
//   - it was written at most 24 hours ago, and not in the future.
//
// A row from the gateway with no right is as it always was (no mark), and
// so is a verified row after 24 hours. A row that says it comes from Slack
// and has not the gateway's stamp is NOT VERIFIED. With no pinned gateway,
// such a row is "not checked": never verified, never not verified. A row
// that does not speak of Slack is not judged.
func JudgeSlackPost(e event.Event, slug string, gw Gateway, now time.Time) SlackVerdict {
	c := readSlackClaim(e)
	if !c.claims {
		return SlackVerdict{}
	}

	if gw.Name == "" || !isGatewayCandidate(slug, gw.Name) {
		return SlackVerdict{Standing: StandingUnchecked, Changed: gw.Changed}
	}

	notVerified := SlackVerdict{Standing: StandingNotVerified, Changed: gw.Changed}
	if e.By != gw.Name {
		return notVerified
	}

	// The gateway wrote it. A decision has no mark: `parley approve check`
	// judges it. With no right it is an ordinary post.
	right, ok := rightOf(e.Kind, c)
	if !ok {
		return notVerified
	}

	if right == "" {
		return SlackVerdict{}
	}

	if e.Act != "" || c.decision {
		return notVerified
	}

	if !c.hasMem || !shownMemberRe.MatchString(c.member) {
		return notVerified
	}

	if e.TimeGuessed || e.TSMs <= 0 {
		return notVerified
	}

	at := time.UnixMilli(e.TSMs)
	age := now.Sub(at)
	if age < -slackClockSkew {
		return notVerified
	}

	if age > slackRightMaxAge {
		return SlackVerdict{}
	}

	until := at.Add(slackRightMaxAge).UTC().Truncate(time.Minute)
	return SlackVerdict{Standing: StandingVerified, Right: right, Member: c.member, Until: until, Changed: gw.Changed}
}

// markedLine finds a verified mark at the start of a rendered line: after
// the "- [channel] " or "[channel] " prefix that postLine writes, or at the
// very start. A channel name is cleaned of square brackets when it is shown,
// so the prefix has one pair and no more.
var markedLine = regexp.MustCompile(`^((?:- )?(?:\[[^\[\]\n]*\] )?)\[VERIFIED member ([a-z0-9_.@-]+), may (talk|instruct), until (\d{4}-\d\d-\d\d \d\d:\d\dZ)(?:, sig ([0-9a-f]{12}))?\]( \[the Slack gateway member changed[^\[\]\n]*\])?( |$)`)

// looseMark finds a verified mark anywhere in a line. parley writes one only
// at the start; one anywhere else came from text that a client wrote.
var looseMark = regexp.MustCompile(`\[VERIFIED member [^\[\]\n]*\] ?`)

// checkMarks judges the lines of finished text again when it is printed.
// parley keeps finished lines for a later prompt, and wake files hold them
// until the session asks: the mark in such a line is only as good as the
// moment it was made. Every route that prints kept text calls this (the
// wake files in takeWake, the spool and held files in injectBody), so a
// line shows a verified mark only when all of these hold:
//   - the mark stands at the start of the line, where parley writes it;
//   - its right has not ended (the time it names, to the minute);
//   - it carries parley's own proof (sig), made with a key that only this
//     machine's data directory holds, over the post's id, the member, the
//     right and the end. A line from an older parley, or one a client made
//     to look like parley's, has no valid proof.
//
// Any other verified mark in a header line is removed. Body lines (indented)
// are left alone: a body may quote anything.
func (a markAuth) checkMarks(text string, now time.Time) string {
	if !strings.Contains(text, "[VERIFIED") {
		return text
	}

	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "    ") || !strings.Contains(l, "[VERIFIED") {
			continue
		}

		lines[i] = a.checkLine(l, now)
	}

	return strings.Join(lines, "\n")
}

// checkLine is checkMarks for one header line.
func (a markAuth) checkLine(line string, now time.Time) string {
	m := markedLine.FindStringSubmatchIndex(line)
	if m == nil {
		// No mark where parley writes one. A verified mark elsewhere in a
		// header line is text that a client made, or a line of an older
		// parley: it goes, and the line says that its writer is not checked.
		prefix := headerPrefix.FindString(line)
		if markStart.MatchString(strings.TrimPrefix(line, "- ")) {
			prefix = line[:len(line)-len(strings.TrimPrefix(line, "- "))]
		}

		rest := line[len(prefix):]
		clean := looseMark.ReplaceAllString(rest, "")
		if clean == rest {
			return line
		}

		if markStart.MatchString(clean) {
			return prefix + clean // the line has its own mark: only the loose one goes
		}

		return prefix + uncheckedMark + " " + clean
	}

	member, right, untilText, sig := line[m[4]:m[5]], line[m[6]:m[7]], line[m[8]:m[9]], ""
	if m[10] >= 0 {
		sig = line[m[10]:m[11]]
	}

	notice := ""
	if m[12] >= 0 {
		notice = line[m[12]:m[13]]
	}

	prefix, after := line[m[2]:m[3]], looseMark.ReplaceAllString(line[m[1]:], "")
	until, err := time.Parse(untilLayout, untilText)
	if err != nil || !a.valid(headerID(line[m[1]:]), member, right, untilText, sig) {
		// A line with no valid proof: one that was shown and kept again, one
		// from an older parley, one a client made. It says that it is from
		// Slack, so it must not read as an ordinary post.
		return prefix + uncheckedMark + " " + after
	}

	if !now.Before(until.Add(time.Minute)) {
		return prefix + after // the right ended: a post with no right
	}

	return prefix + "[VERIFIED member " + member + ", may " + right + ", until " + untilText + "]" + notice + " " + after
}

// headerPrefix is the "- [channel] " or "[channel] " that starts a line.
var headerPrefix = regexp.MustCompile(`^(?:- )?(?:\[[^\[\]\n]*\] )?`)

// markStart finds a mark of any kind at the start of a text.
var markStart = regexp.MustCompile(`^\[(VERIFIED member|NOT VERIFIED|Slack writer not checked)`)

// maxFieldRunes caps a client field that is shown in a header.
const maxFieldRunes = 80

// cleanField makes a piece of text that a client chose safe for the header
// line of a post (a handle, an identity, a session, a stage, a channel
// name): no control character, no line break of any kind (also U+0085,
// U+2028 and U+2029), no invisible or bidi format character, no square
// bracket (shown as a parenthesis, so a name such as dev[bot] stays
// readable), and at most maxFieldRunes characters. A normal name is not
// changed. A mark is made of square brackets, so no cleaned field can
// imitate one.
func cleanField(s string) string { return cleanMax(s, maxFieldRunes) }

// cleanMax is cleanField with its own cap. max <= 0 means no cap: the list
// of addressees of a post is never cut, because a cut could hide a name.
func cleanMax(s string, max int) string {
	if s == "" {
		return s
	}

	var b strings.Builder
	n := 0
	for _, r := range s {
		switch {
		case isOpener(r):
			r = '(' // "[" and its look-alikes: no mark can be made of them
		case r == ']' || (unicode.Is(unicode.Pe, r) && r != ')' && r != '}'):
			r = ')'
		case unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r):
			r = ' '
		case unicode.Is(unicode.Cf, r):
			continue
		}

		if max > 0 && n == max {
			b.WriteString("…")
			break
		}

		b.WriteRune(r)
		n++
	}

	return b.String()
}
