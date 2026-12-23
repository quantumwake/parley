// Package posttext holds the text rules every parley client applies to
// what a post shows: the cleaning of a client-chosen field, the speaker
// label, the addressees. They are core: the work extension and the core
// both use them. The functions moved here unchanged from pkg/plugin.
package posttext

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/quantumwake/parley/pkg/event"
)

// IsOpener says whether a character opens a bracket: "[" and the other
// opening brackets, but not "(" and "{" (what a mark is changed to).
func IsOpener(r rune) bool {
	switch r {
	case '(', '{', '（', '｛':
		return false
	}

	return r == '[' || unicode.Is(unicode.Ps, r)
}

// PlainLine is a text that a client wrote, made safe to print on one line
// of a list: no line break or control character, no invisible character, no
// square bracket (so no mark), and no cap. Use it for names, descriptions,
// tags, goals and error texts that hold a value of a row.
func PlainLine(s string) string { return CleanMax(s, 0) }

// MaxFieldRunes caps a client field that is shown in a header.
const MaxFieldRunes = 80

// CleanField makes a piece of text that a client chose safe for the header
// line of a post (a handle, an identity, a session, a stage, a channel
// name): no control character, no line break of any kind (also U+0085,
// U+2028 and U+2029), no invisible or bidi format character, no square
// bracket (shown as a parenthesis, so a name such as dev[bot] stays
// readable), and at most MaxFieldRunes characters. A normal name is not
// changed. A mark is made of square brackets, so no cleaned field can
// imitate one.
func CleanField(s string) string { return CleanMax(s, MaxFieldRunes) }

// CleanMax is CleanField with its own cap. max <= 0 means no cap: the list
// of addressees of a post is never cut, because a cut could hide a name.
func CleanMax(s string, max int) string {
	if s == "" {
		return s
	}

	var b strings.Builder
	n := 0
	for _, r := range s {
		switch {
		case IsOpener(r):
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

// ShortSession is the display form of a session id.
func ShortSession(id string) string {
	if len(id) > 8 {
		return id[:8]
	}

	return id
}

func FirstLine(text string, limit int) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSpace(line)
	if len(line) > limit {
		// Cut on a rune boundary, so a multi-byte character is never split.
		cut := limit
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		return line[:cut] + "…"
	}

	return line
}

// Recipients is every addressee on a post. An old row has only To.
func Recipients(e event.Event) []string {
	var out []string
	if to := strings.TrimSpace(e.To); to != "" {
		out = append(out, to)
	}

	for _, c := range e.CC {
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, c)
		}
	}

	return out
}

// SpeakerOf renders who spoke: the handle when the writer declared one,
// qualified by the identity and the session, since handles are
// self-declared and sessions share an identity.
func SpeakerOf(e event.Event) string {
	who := CleanField(e.Identity)
	if who != "" && e.SessionID != "" {
		who += "#" + ShortSession(CleanField(e.SessionID))
	}

	participant := CleanField(e.Participant)
	switch {
	case participant != "" && who != "":
		return participant + " (" + who + ")"
	case participant != "":
		return participant
	case who != "":
		return who
	default:
		return "?"
	}
}

// ToEveryone is an explicit ping of every subscriber (@everyone, @*, --to everyone).
func ToEveryone(to string) bool {
	return strings.EqualFold(strings.TrimSpace(to), "everyone")
}
