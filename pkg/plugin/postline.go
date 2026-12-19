package plugin

// postline.go is the one place that builds the line of a post for a reader
// (an agent, or a person at a terminal): `parley read`, the text that wakes
// a session, the digest, the kept lines. Nothing else builds such a line, and
// no caller adds text before or around it (a test reads the source to prove
// it).
//
// A line is built from typed parts:
//
//	the channel's shown name   cleaned (Subscription.Shown, and again here)
//	the verdict                the only source of a Slack mark (verified.go)
//	the work note              work.go's text, cleaned here: it holds a stage,
//	                           a holder and an outcome that a client wrote
//	the header fields          kind, speaker, recipient, id: cleaned
//	the body                   Markdown, kept as written, always apart from
//	                           the header (see below)
//
// Every part that did not come from the verdict is cleaned of control and
// line-break characters and of square brackets, so no part can make a mark.
// The mark stands first, right after the channel name, before any text a
// client wrote.
//
// The line is built in its stored form: a verified mark carries parley's
// proof (sig), because a line can be kept and printed later. Every route that
// shows a line runs it through markAuth.checkMarks first, which takes the
// proof out and judges the mark again. A reader never sees "sig".
//
// A body stays on the header line only when it is short and holds no "["
// and nothing that looks like a header. Any other body goes on its own
// lines, each starting with four spaces, so no body line can pass for a
// post line, and every kind of line break in a body is turned into "\n".

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/quantumwake/parley/pkg/event"
)

// lineForm is where a post line is shown.
type lineForm int

const (
	// formList is a line of the injected digest: "- [channel] post".
	formList lineForm = iota
	// formWake is a line that a wait or a wake prints: "[channel] post".
	formWake
	// formBare is a line of `parley read`, which names the channel itself:
	// "post".
	formBare
)

// postLine is one post to show.
type postLine struct {
	Form    lineForm
	Channel string // the channel's name, as it is shown; also named in the note of a cut body
	Work    string // what work.go says of the post's place in the work (an untrusted text); "" for none
	Judge   *postJudge
	Event   event.Event
	Pos     int64 // the position after the row
	Limit   int   // > 0 caps the body and says how to fetch the rest
}

// renderPostLine builds the line of one post. See the file comment.
func renderPostLine(p postLine) string {
	e := p.Event
	channel := shownChannel(p.Channel)
	var m map[string]any
	_ = json.Unmarshal(e.Content, &m)
	text, _ := m["text"].(string)
	text = neutralizeMarks(lineBreaks.Replace(text))
	text = strings.TrimRight(text, "\n")

	who := speakerOf(e)
	if via := cleanField(viaText(e.Via)); via != "" {
		who += " (" + via + ")"
	}

	extra := ""
	if e.To != "" && e.To != "*" {
		extra += " to:" + cleanMax(e.To, 0)
	}

	if e.ReplyTo != "" {
		extra += " reply-to:" + cleanField(e.ReplyTo)
	}

	extra += actionNote(m)

	if p.Limit > 0 && len(text) > p.Limit {
		cut := p.Limit
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}

		text = text[:cut] + fmt.Sprintf("\n[... %d more bytes: `parley read %s --from %d --peek`]", len(text)-cut, channel, p.Pos-1)
	}

	var b strings.Builder
	switch p.Form {
	case formList:
		b.WriteString("- [" + channel + "] ")
	case formWake:
		b.WriteString("[" + channel + "] ")
	}

	if mark := p.Judge.judge(e).StoredMark(); mark != "" {
		b.WriteString(mark + " ")
	}

	if w := workNote(p.Work); w != "" {
		b.WriteString(w + " ")
	}

	fmt.Fprintf(&b, "%s %s%s (%s) @%d", cleanField(string(e.Kind)), who, extra, cleanField(e.ID), p.Pos-1)
	if inlineBody(text) {
		b.WriteString(": " + text)
		return b.String()
	}

	b.WriteString(":\n" + indent(text, "    "))
	return b.String()
}

// workNote is work.go's text for a post, as a bracketed note. It holds text
// that clients chose (a stage, a holder, an outcome), so it is cleaned as a
// whole: the note keeps its own pair of brackets and nothing inside it can
// close it. A note that would open with the words of a mark gets "note:"
// first, so a note is never taken for a mark. A cap of 300 characters keeps a long stage from filling the line.
func workNote(w string) string {
	w = strings.TrimSpace(w)
	if w == "" {
		return ""
	}

	w = strings.TrimPrefix(w, "[")
	w = strings.TrimSuffix(w, "]")
	w = cleanMax(w, 300)
	if markish(w) {
		return "[note: " + w + "]"
	}

	return "[" + w + "]"
}

// markish says whether a text opens with the words of a mark.
func markish(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	for _, w := range []string{"verified", "not verified", "slack writer"} {
		if strings.HasPrefix(lower, w) {
			return true
		}
	}

	return false
}

// shownChannel is a channel's name as it is shown inside "[...]". It is
// cleaned, and a name that begins with the words of a mark gets a "#" in
// front, so the name's own brackets never read as a mark.
func shownChannel(name string) string {
	name = cleanField(name)
	if markish(name) {
		return "#" + name
	}

	return name
}

// inlineBody says whether a body may stay on the header line: one line, at
// most 120 bytes, no "[" and nothing that reads as a header ("(id) @n:").
func inlineBody(text string) bool {
	return !strings.Contains(text, "\n") && len(text) <= 120 && !strings.Contains(text, "[") && !postHeader.MatchString(text)
}

// lineBreaks turns every kind of line break in a body into "\n", so that
// each line of a body is indented and none can start a header of its own.
var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n", "\x1c", "\n", "\x1d", "\n", "\x1e", "\n", "\u0085", "\n", " ", "\n", " ", "\n")

// formatPost renders one post, bare, with no Slack judgement: what
// `parley read` would print for a post that makes no Slack claim.
func formatPost(e event.Event, name string, pos int64, limit int) string {
	return renderPostLine(postLine{Form: formBare, Channel: name, Event: e, Pos: pos + 1, Limit: limit})
}

// --- the proof that a kept line's mark was made by this parley ---

// markAuth signs and checks the verified marks of this machine. The key is
// in a file of the data directory that only this user can read; no client
// ever sees it.
type markAuth struct{ key []byte }

var (
	memKeyOnce sync.Once
	memKey     []byte
)

// newMarkAuth loads the key of env's data directory, or makes it. Without a
// file it uses a key of this process only: a mark then proves nothing to
// another process, so a kept line is shown without it.
func newMarkAuth(env Env) markAuth {
	if env.DataDir != "" {
		if key := loadMarkKey(filepath.Join(env.DataDir, "slack-mark.key")); key != nil {
			return markAuth{key: key}
		}
	}

	memKeyOnce.Do(func() { memKey = freshKey() })
	return markAuth{key: memKey}
}

// loadMarkKey reads the key file. A file that is missing, empty or short is
// made again under a lock, in one step: the new key is written to a temporary
// file (mode 0600) and renamed, so no other process reads half a key. nil
// means this process has no key file and uses its own key.
func loadMarkKey(path string) []byte {
	if key := readMarkKey(path); key != nil {
		return key
	}

	var key []byte
	err := withPinLock(path, func() error {
		if key = readMarkKey(path); key != nil {
			return nil // another process made it while this one waited
		}

		fresh := freshKey()
		if fresh == nil {
			return errors.New("no random key")
		}

		hexKey := []byte(hex.EncodeToString(fresh))
		if err := writeFileAtomic(path, hexKey); err != nil {
			return err
		}

		key = hexKey
		return nil
	})
	if err != nil {
		return nil
	}

	return key
}

// readMarkKey is the key in the file, or nil when it is missing or short.
func readMarkKey(path string) []byte {
	b, err := os.ReadFile(path)
	if err != nil || len(b) < 32 {
		return nil
	}

	return b
}

func freshKey() []byte {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil
	}

	return b
}

// A local process of the same user can read and write these files (the key and
// the pin); that is outside of what the mark proves. The mark proves that a
// line was made by this parley and the gateway's stamp, not that the machine
// is safe from its own user.
//
// sign is the proof for a mark: 12 hex characters of an HMAC over the
// post's id, the member, the right and the end of the right.
func (a markAuth) sign(id, member, right, until string) string {
	if len(a.key) == 0 {
		return ""
	}

	h := hmac.New(sha256.New, a.key)
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s", id, member, right, until)
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// valid says whether sig is the proof for these parts.
func (a markAuth) valid(id, member, right, until, sig string) bool {
	want := a.sign(id, member, right, until)
	return want != "" && sig != "" && hmac.Equal([]byte(want), []byte(sig))
}

// plainLine is a text that a client wrote, made safe to print on one line
// of a list: no line break or control character, no invisible character, no
// square bracket (so no mark), and no cap. Use it for names, descriptions,
// tags, goals and error texts that hold a value of a row.
func plainLine(s string) string { return cleanMax(s, 0) }

// neutralizeMarks changes the opening bracket of every text in a body that a
// reader takes for one of parley's marks (the verified mark, the not-verified
// mark and the writer-not-checked mark) into "(". A reader does
// not see letter case, spaces, invisible or combining characters, nor the
// difference between "[" and its full-width or look-alike forms, so the
// text is judged without them. Any other text with brackets (a Markdown
// link, "[x]", an array, code) is left as it is. Only the header of a line
// carries a true mark; a body never does. Every route that shows a body
// calls this. `--json` output is raw by design.
func neutralizeMarks(s string) string {
	if !strings.ContainsFunc(s, isOpener) {
		return s
	}

	r := []rune(s)
	for i, c := range r {
		if isOpener(c) && readsAsMark(r[i+1:]) {
			r[i] = '('
		}
	}

	return string(r)
}

// isOpener says whether a character opens a bracket: "[" and the other
// opening brackets, but not "(" and "{" (what a mark is changed to).
func isOpener(r rune) bool {
	switch r {
	case '(', '{', '（', '｛':
		return false
	}

	return r == '[' || unicode.Is(unicode.Ps, r)
}

// markShape is how a mark starts, after the opening bracket, as a reader
// reads it: letters folded to lower case and to Latin, one space between
// words, nothing invisible. The words must end, and a member must follow
// "verified member". An ordinary text such as "[verified members](url)",
// "[not verified](url)" or "arr[verifiedMemberCount]" is not one.
var markShape = regexp.MustCompile(`^(verified member [^ ,\]\)]+([ ,\]\)]|$)|not verified ?:|slack writer not` + ` checked([^a-z0-9]|$))`)

// readsAsMark says whether the text after an opening bracket reads as the
// start of a mark.
func readsAsMark(after []rune) bool {
	var b strings.Builder
	start := true
	for _, x := range after {
		if start && (x == '*' || x == '`' || x == '_') {
			continue // Markdown signs right after the bracket do not hide a mark
		}

		start = false
		switch {
		case unicode.IsSpace(x) || x == '\u2800' || x == '\u115f' || x == '\u1160' || x == '\u3164':
			if b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
				b.WriteByte(' ')
			}

			continue
		case unicode.IsControl(x) || unicode.In(x, unicode.Cf, unicode.Mn, unicode.Mc, unicode.Me):
			continue
		case x >= 0xff21 && x <= 0xff3a, x >= 0xff41 && x <= 0xff5a:
			x -= 0xfee0 // full-width letters
		}

		x = unicode.ToLower(x)
		if latin, ok := lookAlike[x]; ok {
			x = latin
		}

		b.WriteRune(x)
		if b.Len() >= 40 {
			break
		}
	}

	return markShape.MatchString(b.String())
}

// lookAlike maps the Cyrillic and Greek lower-case letters that look like
// the Latin letters of the three marks. No more is tried: the rule that
// carries the rest is that a mark counts only at the head of a line that
// parley itself prints, directly after the channel.
var lookAlike = map[rune]rune{
	'\u0430': 'a', '\u0435': 'e', '\u043e': 'o', '\u0441': 'c', '\u0456': 'i', '\u0455': 's', '\u043a': 'k',
	'\u043c': 'm', '\u043d': 'h', '\u0442': 't', '\u0432': 'b', '\u0475': 'v', '\u0501': 'd', '\u051d': 'w',
	'\u04bb': 'h', '\u0440': 'p', '\u0445': 'x',
	'\u03b1': 'a', '\u03b5': 'e', '\u03b9': 'i', '\u03ba': 'k', '\u03bd': 'v', '\u03bf': 'o', '\u03c1': 'p',
	'\u03c4': 't', '\u03c5': 'u', '\u03b7': 'n', '\u03c9': 'w',
}
