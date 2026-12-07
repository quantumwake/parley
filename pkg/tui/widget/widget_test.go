package widget

import (
	"regexp"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

func init() {
	// Colour on, at a fixed depth, so a test sees the same escapes on
	// every machine (and the width checks count with styling on).
	lipgloss.SetColorProfile(termenv.ANSI256)
}

const sample = "## Plan\n\nWe **should** fix the `migrate` race; see [the issue](https://example.com/1) before anything else, because the retry hides it.\n\n- one\n- two\n\n| stage | owner |\n|-------|-------|\n| build | alice |\n\n```go\nfunc main() { fmt.Println(\"hello, parley\") }\n```\n"

var dark = Theme{Color: true, Dark: true}

// colour is an SGR sequence that sets a colour (bold and underline are
// not colour, and NO_COLOR leaves them).
var colour = regexp.MustCompile(`\x1b\[[0-9;]*(3[0-9]|4[0-9]|9[0-7]|10[0-7])(;[0-9;]*)?m`)

// A body is wrapped to the width it is given: no line an eye sees is
// wider, at either width, and a resize renders it again.
func TestMarkdownWrapsAtTheWidthItIsGiven(t *testing.T) {
	md := NewMarkdown(dark)
	for _, w := range []int{40, 72} {
		lines := md.Lines("p1", sample, w)
		for _, l := range lines {
			if got := xansi.StringWidth(l); got > w {
				t.Fatalf("width %d: a line is %d wide: %q", w, got, xansi.Strip(l))
			}
		}
	}

	if a, b := len(md.Lines("p1", sample, 40)), len(md.Lines("p1", sample, 72)); a <= b {
		t.Fatalf("a narrower pane did not wrap more: %d lines at 40, %d at 72", a, b)
	}
}

// The markdown is rendered, not shown raw: emphasis loses its stars, the
// table gets rules, and the code block is coloured token by token.
func TestMarkdownIsRenderedNotShownRaw(t *testing.T) {
	lines := NewMarkdown(dark).Lines("p1", sample, 72)
	text := xansi.Strip(strings.Join(lines, "\n"))
	if strings.Contains(text, "**should**") {
		t.Fatalf("emphasis shown raw:\n%s", text)
	}

	if !strings.Contains(text, "─") || !strings.Contains(text, "alice") {
		t.Fatalf("the table is not drawn:\n%s", text)
	}

	for _, l := range lines {
		if !strings.Contains(xansi.Strip(l), "Println") {
			continue
		}

		if strings.Count(l, "\x1b[") < 4 {
			t.Fatalf("the code line is not highlighted: %q", l)
		}

		return
	}

	t.Fatalf("no code line:\n%s", text)
}

// A tab in a code block is drawn as spaces: a terminal draws a tab as a
// jump, and the jump leaves whatever was on screen showing through.
func TestATabIsDrawnAsSpaces(t *testing.T) {
	lines := NewMarkdown(dark).Lines("tab", "```go\nfunc f() {\n\treturn\n}\n```", 60)
	for _, l := range lines {
		if strings.Contains(l, "\t") {
			t.Fatalf("a tab reached the screen: %q", l)
		}
	}
}

// A render is kept: the same post at the same width is not rendered
// again, which is what keeps scrolling smooth.
func TestMarkdownRendersAPostOncePerWidth(t *testing.T) {
	md := NewMarkdown(dark)
	a := md.Lines("p1", sample, 50)
	b := md.Lines("p1", "something else entirely", 50)
	if &a[0] != &b[0] {
		t.Fatal("the second call at the same width rendered again")
	}
}

// Under NO_COLOR nothing is coloured, and badges are bracketed so they
// still stand apart.
func TestNoColourMeansNoEscapes(t *testing.T) {
	plain := Theme{}
	lines, _ := Card(NewMarkdown(plain), Post{ID: "p", Kind: "move", Stage: "build", Identity: "alice", Text: sample, At: time.Now()}, CardOptions{Width: 60}, plain)
	out := strings.Join(lines, "\n")
	if colour.MatchString(out) {
		t.Fatalf("colour under NO_COLOR:\n%q", out)
	}

	if !strings.Contains(out, "[MOVE → build]") {
		t.Fatalf("no bracketed badge:\n%s", out)
	}
}

// Every kind a person acts on has its badge; a comment has none.
func TestBadgesSayTheKindAndItsField(t *testing.T) {
	cases := map[[3]string]string{
		{"request", "", ""}:            "REQUEST",
		{"request", "build", ""}:       "REQUEST · build",
		{"claim", "", ""}:              "CLAIM",
		{"move", "review", ""}:         "MOVE → review",
		{"close", "", "resolved"}:      "CLOSE · resolved",
		{"close", "", "handed_over"}:   "CLOSE · handed_over",
		{"question", "", ""}:           "QUESTION",
		{"answer", "", ""}:             "ANSWER",
		{"report", "", ""}:             "REPORT",
		{"status", "", ""}:             "STATUS",
		{"post.comment", "", ""}:       "",
		{"comment", "ignored", "nope"}: "",
	}
	for in, want := range cases {
		got := xansi.Strip(Badge(in[0], in[1], in[2], dark))
		if strings.TrimSpace(got) != want {
			t.Errorf("Badge%v = %q, want %q", in, got, want)
		}
	}
}

// A card says who wrote the post (handle and identity), when, its kind,
// and what it answers.
func TestACardSaysWhoWhenWhatAndWhatItAnswers(t *testing.T) {
	p := Post{ID: "01J0000000000000000000ZZZZ", Pos: 41, Kind: "claim", Handle: "reviewer", Identity: "alice@example.com", Session: "abcdef0123456789",
		ReplyTo: "01J00000000000000000REQ123", Text: "taking it", At: time.Now().Add(-3 * time.Minute)}
	lines, _ := Card(NewMarkdown(dark), p, CardOptions{Width: 100, Parent: "bob: can someone take the flaky test?"}, dark)
	head := xansi.Strip(strings.Join(lines, "\n"))
	for _, want := range []string{"reviewer", "alice@example.com#abcdef01", "3m ago", "CLAIM", "@41", "↳ re bob: can someone take the flaky test?", "taking it"} {
		if !strings.Contains(head, want) {
			t.Fatalf("the card does not say %q:\n%s", want, head)
		}
	}

	lines, _ = Card(NewMarkdown(dark), p, CardOptions{Width: 100}, dark)
	if !strings.Contains(xansi.Strip(strings.Join(lines, "\n")), "↳ re …00REQ123") {
		t.Fatalf("a reply to a post out of view does not name it:\n%s", xansi.Strip(strings.Join(lines, "\n")))
	}
}

// A long post folds behind enter, and says how much is folded; expanded it
// shows everything.
func TestALongPostFolds(t *testing.T) {
	long := strings.Repeat("a line of the report\n\n", 30)
	md := NewMarkdown(dark)
	p := Post{ID: "long", Identity: "alice", Text: long, At: time.Now()}
	folded, isFolded := Card(md, p, CardOptions{Width: 80, Fold: 6}, dark)
	if !isFolded || !strings.Contains(xansi.Strip(strings.Join(folded, "\n")), "more lines · enter expands") {
		t.Fatalf("a long post is not folded:\n%s", xansi.Strip(strings.Join(folded, "\n")))
	}

	open, isFolded := Card(md, p, CardOptions{Width: 80, Fold: 6, Expanded: true}, dark)
	if isFolded || len(open) <= len(folded) {
		t.Fatalf("expanded shows %d lines, folded %d", len(open), len(folded))
	}

	short, isFolded := Card(md, Post{ID: "s", Identity: "a", Text: "one\n\ntwo"}, CardOptions{Width: 80, Fold: 6}, dark)
	if isFolded || strings.Contains(xansi.Strip(strings.Join(short, "\n")), "expands") {
		t.Fatal("a short post was folded")
	}
}

// Every card line fits the width it was given, header included.
func TestACardFitsItsWidth(t *testing.T) {
	p := Post{ID: "w", Pos: 12345, Kind: "close", Outcome: "handed_over", Handle: "a-very-long-handle-name", Identity: "someone.with.a.long.address@example.com",
		Session: "0123456789abcdef", To: "everyone-else", ReplyTo: "01J0000000000000000000ZZZZ", Text: sample, At: time.Now()}
	for _, w := range []int{40, 100} {
		lines, _ := Card(NewMarkdown(dark), p, CardOptions{Width: w, Depth: 2, Parent: strings.Repeat("x", 200)}, dark)
		for _, l := range lines {
			if got := xansi.StringWidth(l); got > w {
				t.Fatalf("width %d: a line is %d wide: %q", w, got, xansi.Strip(l))
			}
		}
	}
}

func TestAgo(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	cases := map[time.Duration]string{
		2 * time.Second:  "now",
		45 * time.Second: "45s ago",
		3 * time.Minute:  "3m ago",
		2 * time.Hour:    "2h ago",
		50 * time.Hour:   "2d ago",
	}
	for d, want := range cases {
		if got := Ago(now.Add(-d), now); got != want {
			t.Errorf("Ago(-%s) = %q, want %q", d, got, want)
		}
	}
}

// Typed text that spells a key's name is text: a burst of runes reading
// "ctrl+s" is not a send, and "esc" does not close the composer.
func TestTypedKeyNamesAreText(t *testing.T) {
	c := NewComposer(dark, Draft{})
	for _, word := range []string{"ctrl+s", "esc", "tab", "ctrl+t"} {
		var act Action
		c, _, act = c.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(word)})
		if act != ActionNone {
			t.Fatalf("typing %q acted: %v", word, act)
		}
	}

	if d := c.Draft(); d.Text != "ctrl+sesctabctrl+t" || d.Kind != "comment" {
		t.Fatalf("draft %+v", d)
	}

	if _, _, act := c.Update(tea.KeyMsg{Type: tea.KeyCtrlS}); act != ActionSend {
		t.Fatal("ctrl+s did not send")
	}
}

// The fields a kind needs are asked inline: a move asks its stage, a
// close cycles its outcome, a claim asks its subject; tab reaches them.
func TestTheComposerAsksTheFieldsAKindNeeds(t *testing.T) {
	c := NewComposer(dark, Draft{Kind: "move"})
	if v := xansi.Strip(c.View()); !strings.Contains(v, "stage (required)") || !strings.Contains(v, "evidence") {
		t.Fatalf("a move does not ask its stage:\n%s", v)
	}

	c, _, _ = c.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("ship it")})
	c, _, _ = c.Update(tea.KeyMsg{Type: tea.KeyTab})
	c, _, _ = c.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("review")})
	if d := c.Draft(); d.Text != "ship it" || d.Stage != "review" {
		t.Fatalf("draft %+v", d)
	}

	c = NewComposer(dark, Draft{Kind: "close"})
	c, _, _ = c.Update(tea.KeyMsg{Type: tea.KeyCtrlO})
	if d := c.Draft(); d.Outcome != "handed_over" {
		t.Fatalf("ctrl+o: outcome %q", d.Outcome)
	}

	if v := xansi.Strip(c.View()); !strings.Contains(v, "outcome ‹handed_over›") {
		t.Fatalf("a close does not show its outcome:\n%s", v)
	}

	if d := NewComposer(dark, Draft{Kind: "comment", Outcome: "dropped"}).Draft(); d.Outcome != "" {
		t.Fatalf("a comment carries an outcome: %+v", d)
	}
}

// The sign-in panel fits its width, a long outcome wrapped under its own
// indent.
func TestTheSignInPanelFitsItsWidth(t *testing.T) {
	p := SignInPanel{Issuer: "http://127.0.0.1:18478", URL: "http://127.0.0.1:18478/device", Code: "WDJB-MJHT", State: SignInFailed,
		Message: "oidcauth: discovery: http://127.0.0.1:18478/.well-known/openid-configuration answered 404 Not Found"}
	for _, l := range strings.Split(p.View(60, time.Now(), dark), "\n") {
		if xansi.StringWidth(l) > 60 {
			t.Fatalf("a line is %d wide: %q", xansi.StringWidth(l), xansi.Strip(l))
		}

		if plain := xansi.Strip(l); strings.TrimSpace(plain) != "" && !strings.HasPrefix(plain, "  ") && !strings.HasPrefix(plain, "SIGN IN") {
			t.Fatalf("a wrapped line lost its indent: %q", plain)
		}
	}
}
