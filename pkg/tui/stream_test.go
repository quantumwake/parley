package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/tui/widget"
)

// posts makes n posts from position from, each a few lines long.
func posts(from, n int) []plugin.PostRow {
	var out []plugin.PostRow
	for i := from; i < from+n; i++ {
		out = append(out, plugin.PostRow{
			Pos: int64(i), ID: fmt.Sprintf("01J%023d", i), Kind: "comment", Identity: "alice", Participant: "lead",
			Text: fmt.Sprintf("post %d\n\n- a point\n- another", i), At: time.Now().Add(-time.Minute),
		})
	}

	return out
}

// streamModel is a model with a stream open on name at 100x30.
func streamModel(name string, rows []plugin.PostRow) model {
	theme := widget.Theme{Color: true, Dark: true}
	m := model{width: 100, height: 30, view: viewStream, theme: theme, md: widget.NewMarkdown(theme)}
	m.st = stream{name: name, follow: true, expanded: map[string]bool{}, polling: true}
	next, _ := m.streamLoaded(streamMsg{name: name, posts: rows, next: int64(len(rows)), initial: true})
	return next.(model)
}

func bottom(m model) int {
	lines, _ := m.layout()
	return max(len(lines)-m.streamRoom(), 0)
}

// At the bottom, the view follows: a new post scrolls into view and is
// selected.
func TestTheStreamFollowsNewPostsAtTheBottom(t *testing.T) {
	m := streamModel("platform", posts(0, 20))
	if m.st.offset != bottom(m) || m.st.selected != 19 {
		t.Fatalf("opened at offset %d (bottom %d), selected %d", m.st.offset, bottom(m), m.st.selected)
	}

	next, _ := m.streamLoaded(streamMsg{name: "platform", posts: posts(20, 2), next: 22})
	m = next.(model)
	if m.st.offset != bottom(m) || m.st.selected != 21 || !m.st.follow {
		t.Fatalf("after new posts: offset %d (bottom %d), selected %d, follow %v", m.st.offset, bottom(m), m.st.selected, m.st.follow)
	}

	if !strings.Contains(xansi.Strip(m.View()), "post 21") {
		t.Fatalf("the newest post is not on screen:\n%s", xansi.Strip(m.View()))
	}
}

// Scrolled up, the view keeps its place: new posts are counted, not
// jumped to, until G.
func TestTheStreamKeepsItsPlaceWhenScrolledUp(t *testing.T) {
	m := streamModel("platform", posts(0, 20))
	for range 5 {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("k")})
		m = next.(model)
	}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	m = next.(model)
	at, sel := m.st.offset, m.st.selected
	if m.st.follow || at >= bottom(m) {
		t.Fatalf("not scrolled up: offset %d, bottom %d", at, bottom(m))
	}

	next, _ = m.streamLoaded(streamMsg{name: "platform", posts: posts(20, 3), next: 23})
	m = next.(model)
	if m.st.offset != at || m.st.selected != sel {
		t.Fatalf("a new post moved the view: offset %d→%d, selected %d→%d", at, m.st.offset, sel, m.st.selected)
	}

	if !strings.Contains(m.statusBar(100), "↓ 3 new") {
		t.Fatalf("the new posts are not counted: %s", m.statusBar(100))
	}

	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	m = next.(model)
	if m.st.offset != bottom(m) || m.st.selected != 22 || !m.st.follow {
		t.Fatalf("G did not go to the end: offset %d, selected %d", m.st.offset, m.st.selected)
	}
}

// A resize renders the stream at the new width: no line is wider than
// the terminal.
func TestTheStreamWrapsToTheTerminalOnResize(t *testing.T) {
	rows := posts(0, 3)
	rows[1].Text = strings.Repeat("a long sentence that has to wrap somewhere sensible ", 6) + "\n\n```sh\nparley post platform --kind comment --text-file - < a-very-long-file-name-for-the-body.md\n```"
	m := streamModel("platform", rows)
	for _, w := range []int{100, 60} {
		next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: 30})
		m = next.(model)
		for _, l := range strings.Split(m.streamView(), "\n") {
			if got := xansi.StringWidth(l); got > w {
				t.Fatalf("width %d: a line is %d wide: %q", w, got, xansi.Strip(l))
			}
		}
	}
}

// Enter expands the selected long post, and again folds it.
func TestEnterExpandsTheSelectedLongPost(t *testing.T) {
	rows := posts(0, 2)
	rows[1].Text = strings.Repeat("a paragraph of the long report\n\n", 40)
	m := streamModel("platform", rows)
	folded, _ := m.layout()
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	open, _ := m.layout()
	if len(open) <= len(folded) || !m.st.expanded[rows[1].ID] {
		t.Fatalf("enter did not expand: %d lines folded, %d open", len(folded), len(open))
	}

	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if again, _ := next.(model).layout(); len(again) != len(folded) {
		t.Fatalf("enter again did not fold: %d lines", len(again))
	}
}

// A reply is drawn under what it answers, indented, and names it.
func TestAReplyIsIndentedUnderWhatItAnswers(t *testing.T) {
	rows := posts(0, 2)
	rows[1].ReplyTo, rows[1].Participant, rows[1].Text = rows[0].ID, "reviewer", "agreed"
	m := streamModel("platform", rows)
	view := xansi.Strip(m.streamView())
	if !strings.Contains(view, "  ┃ ↳ re lead: post 0") {
		t.Fatalf("the reply is not indented under its parent:\n%s", view)
	}
}

// A stale read (another conversation, opened before this one) is dropped.
func TestAReadForAnotherConversationIsDropped(t *testing.T) {
	m := streamModel("platform", posts(0, 2))
	next, _ := m.streamLoaded(streamMsg{name: "other", posts: posts(5, 4), next: 9, initial: true})
	if got := next.(model); len(got.st.posts) != 2 || got.st.name != "platform" {
		t.Fatalf("a read for another conversation was taken: %d posts", len(got.st.posts))
	}
}

// The title fits the terminal: at 100 columns in a conversation every tab
// still shows, the others by number.
func TestTheTitleFitsANarrowTerminal(t *testing.T) {
	m := streamModel("platform", posts(0, 1))
	m.who = "someone.with.a.long.name@example.com"
	for _, w := range []int{100, 160} {
		m.width = w
		head := strings.SplitN(m.View(), "\n", 2)[0]
		if got := xansi.StringWidth(head); got > w {
			t.Fatalf("width %d: the title is %d wide: %q", w, got, xansi.Strip(head))
		}

		if plain := xansi.Strip(head); !strings.Contains(plain, "1 CHANNELS") || !strings.Contains(plain, " 4 ") && !strings.Contains(plain, "4 SETTINGS") {
			t.Fatalf("width %d: %q", w, plain)
		}
	}
}

// The status bar counts the rows that the stream could not read, over all
// its reads.
func TestTheStreamSaysHowManyRowsItCouldNotRead(t *testing.T) {
	m := streamModel("platform", posts(1, 1))
	if s := m.streamStatus(); strings.Contains(s, "not readable") {
		t.Fatalf("no row was skipped: %q", s)
	}

	next, _ := m.streamLoaded(streamMsg{name: "platform", next: 3, skipped: 1})
	next, _ = next.(model).streamLoaded(streamMsg{name: "platform", posts: posts(3, 1), next: 5, skipped: 1})
	if s := next.(model).streamStatus(); !strings.Contains(s, "2 not readable") {
		t.Fatalf("two rows were skipped: %q", s)
	}
}
