package widget

import (
	"fmt"
	"strings"
	"time"

	xansi "github.com/charmbracelet/x/ansi"
)

// Post is one post as a card draws it. A caller fills it from wherever its
// posts come from; nothing here reads a store.
type Post struct {
	ID       string
	Pos      int64  // its position in the conversation, shown as @N
	Kind     string // comment, request, claim, move, close, question, answer, report, status, ...
	Handle   string // the handle it spoke under, "" when none
	Identity string // the identity that wrote it
	Session  string // the client session, "" when unknown
	Via      string // an agent session wrote it as this identity, "" when not
	To       string // its first addressee, "" for everyone
	ReplyTo  string // the id of the post it answers
	Text     string // markdown
	Stage    string
	Outcome  string
	Subject  string
	At       time.Time
}

// CardOptions is how one card is laid out.
type CardOptions struct {
	Width    int       // the columns the card may use
	Depth    int       // its thread depth: each level indents it, up to MaxDepth
	Selected bool      // the post under the cursor: its rule is lit
	Expanded bool      // show the whole body even when it is long
	Fold     int       // body lines shown while folded; 0 never folds
	Parent   string    // who the answered post is from and how it starts; "" when not loaded
	Now      time.Time // for the relative time; zero is time.Now
}

// MaxDepth is how deep a reply is indented; deeper replies stay at it, so
// a long exchange does not walk off the right edge.
const MaxDepth = 3

// Card draws p as lines no wider than o.Width, and answers whether its
// body was folded (there is more to show on expand).
//
//	┃ reviewer alice#1a2b3c4d · 3m ago · CLAIM · @41
//	┃ ↳ re bob: can someone take the flaky test?
//	┃ <the body, rendered markdown>
//	┃ ⋯ 18 more lines · enter expands
func Card(md *Markdown, p Post, o CardOptions, t Theme) ([]string, bool) {
	indent := strings.Repeat("  ", min(max(o.Depth, 0), MaxDepth))
	bar := t.Dim().Render("│") + " "
	if o.Selected {
		bar = t.Accent().Render("┃") + " "
	}

	inner := max(o.Width-xansi.StringWidth(indent)-2, minWidth)
	lines := []string{xansi.Truncate(header(p, o.Now, t), inner, "…")}
	if ref := replyLine(p, o.Parent, t); ref != "" {
		lines = append(lines, xansi.Truncate(ref, inner, "…"))
	}

	if p.Subject != "" {
		lines = append(lines, xansi.Truncate(t.Dim().Render("subject: ")+p.Subject, inner, "…"))
	}

	body, folded := foldBody(md.Lines(p.ID, p.Text, inner), o, t)
	lines = append(lines, body...)
	for i, l := range lines {
		lines[i] = indent + bar + l
	}

	return lines, folded
}

// header is the card's first line: who, when, what kind, to whom, where.
func header(p Post, now time.Time, t Theme) string {
	who := p.Handle
	id := p.Identity
	if p.Session != "" && id != "" {
		id += "#" + shortID(p.Session, 8)
	}

	if who == "" {
		who, id = id, ""
	}

	if who == "" {
		who = "?"
	}

	parts := []string{t.Strong().Render(who)}
	if id != "" {
		parts[0] += " " + t.Dim().Render(id)
	}

	if p.Via != "" {
		parts[0] += " " + t.Dim().Render("("+p.Via+")")
	}

	parts = append(parts, t.Dim().Render(Ago(p.At, now)))
	if b := Badge(p.Kind, p.Stage, p.Outcome, t); b != "" {
		parts = append(parts, b)
	}

	if p.To != "" {
		parts = append(parts, t.Accent().Render("→ "+p.To))
	}

	parts = append(parts, t.Dim().Render(fmt.Sprintf("@%d", p.Pos)))
	return strings.Join(parts, t.Dim().Render(" · "))
}

// replyLine names the post p answers: by its author and first words when
// it is loaded, else by id, so a reply out of view still says what it is.
func replyLine(p Post, parent string, t Theme) string {
	if p.ReplyTo == "" {
		return ""
	}

	if parent != "" {
		return t.Dim().Render("↳ re " + parent)
	}

	return t.Dim().Render("↳ re …" + tail(p.ReplyTo, 8))
}

// foldBody cuts a long body to o.Fold lines and says how much is left.
// A body only a couple of lines over the fold is shown whole: folding it
// would hide less than the fold line itself costs.
func foldBody(body []string, o CardOptions, t Theme) ([]string, bool) {
	if o.Fold <= 0 || len(body) <= o.Fold+2 {
		return body, false
	}

	if o.Expanded {
		return append(body, t.Dim().Render("▴ enter folds")), false
	}

	more := len(body) - o.Fold
	out := append([]string(nil), body[:o.Fold]...)
	return append(out, t.Accent().Render(fmt.Sprintf("⋯ %d more lines · enter expands", more))), true
}

// Ago is t as a reader thinks of it: "now", "45s ago", "3m ago", "2h ago",
// "4d ago", then the date. now zero means time.Now.
func Ago(t, now time.Time) string {
	if t.IsZero() {
		return "—"
	}

	if now.IsZero() {
		now = time.Now()
	}

	d := now.Sub(t)
	switch {
	case d < 10*time.Second:
		return "now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}

	return t.Local().Format("Jan 2 2006")
}

// Snippet is the first line of text, cut to n columns: how a reply names
// the post it answers.
func Snippet(text string, n int) string {
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(text), "\n", 2)[0])
	line = strings.TrimLeft(line, "#> -*")
	return xansi.Truncate(strings.TrimSpace(line), n, "…")
}

func shortID(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[:n]
}

// tail is the last n bytes of s: a ULID's prefix is its time, shared by
// every post of the hour, so its end is what tells two apart.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}

	return s[len(s)-n:]
}
