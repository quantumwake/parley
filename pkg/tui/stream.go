package tui

// stream.go — one conversation, read the way a person reads it.
//
// Problem: the stream showed posts as raw text. Decision: render them.
// Posts are markdown
// written by agents and people, so each is drawn as a card (widget.Card):
// who wrote it, when, its kind as a badge, what it answers, and its body
// rendered as markdown at the pane's width. A long body folds behind
// enter. The view follows new posts while it is at the bottom and keeps
// its place while scrolled up.
//
// Reading is a peek, as it always was here: no cursor moves and nothing
// is taken as handled (plugin.ReadPosts). New posts are polled every few
// seconds while the stream is open.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/tui/widget"
)

// streamPoll is how often an open stream asks for new posts.
var streamPoll = 3 * time.Second

// stream is the open conversation: its posts, the one under the cursor,
// and where the view is.
type stream struct {
	name     string
	posts    []plugin.PostRow
	next     int64           // where the next poll reads from
	selected int             // index into posts
	offset   int             // the first line drawn
	follow   bool            // pinned to the bottom: new posts scroll into view
	unseen   int             // posts that arrived while scrolled up
	expanded map[string]bool // long posts opened with enter
	polling  bool            // a poll is in flight
	skipped  int             // rows read here that would not decode
}

// streamMsg is a read of the open conversation: the first (initial) or a
// poll for what came after next.
type streamMsg struct {
	name    string
	posts   []plugin.PostRow
	next    int64
	skipped int
	initial bool
	err     error
}

// streamPollMsg is the poll timer for one conversation.
type streamPollMsg struct{ name string }

// loadStream reads the last streamTail rows of a conversation.
func loadStream(env plugin.Env, name string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		page, err := plugin.ReadPostPage(ctx, env, name, -1, streamTail)
		return streamMsg{name: name, posts: page.Posts, next: page.Next, skipped: page.Skipped, initial: true, err: err}
	}
}

// pollStream reads what came after from.
func pollStream(env plugin.Env, name string, from int64) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		page, err := plugin.ReadPostPage(ctx, env, name, from, 0)
		return streamMsg{name: name, posts: page.Posts, next: page.Next, skipped: page.Skipped, err: err}
	}
}

func schedulePoll(name string) tea.Cmd {
	return tea.Tick(streamPoll, func(time.Time) tea.Msg { return streamPollMsg{name: name} })
}

// openStream starts reading a conversation.
func (m model) openStream(name string) (tea.Model, tea.Cmd) {
	m.st = stream{name: name, follow: true, expanded: map[string]bool{}, polling: true}
	m.view, m.composing = viewStream, false
	return m, loadStream(m.channelEnv(), name)
}

// streamLoaded takes a read into the open stream.
func (m model) streamLoaded(msg streamMsg) (tea.Model, tea.Cmd) {
	if msg.name != m.st.name {
		return m, nil
	}

	m.st.polling = false
	m.err = errString(msg.err)
	if msg.err != nil {
		return m, schedulePoll(m.st.name)
	}

	m.st.skipped += msg.skipped
	if msg.initial {
		m.st.posts, m.st.next = msg.posts, msg.next
		m.st.selected = max(len(m.st.posts)-1, 0)
		m.st.offset = 0
		return m.settle(), schedulePoll(m.st.name)
	}

	m.st.next = msg.next
	if len(msg.posts) == 0 {
		return m, schedulePoll(m.st.name)
	}

	m.st.posts = append(m.st.posts, msg.posts...)
	if m.st.follow {
		m.st.selected = len(m.st.posts) - 1
		return m.settle(), schedulePoll(m.st.name)
	}

	m.st.unseen += len(msg.posts)
	return m, schedulePoll(m.st.name)
}

// streamPolled asks for new posts, unless the stream closed or a read is
// already in flight.
func (m model) streamPolled(msg streamPollMsg) (tea.Model, tea.Cmd) {
	if m.view != viewStream || msg.name != m.st.name || m.st.polling {
		return m, nil
	}

	m.st.polling = true
	return m, pollStream(m.channelEnv(), m.st.name, m.st.next)
}

// streamKey is a key on the stream.
func (m model) streamKey(key string) (tea.Model, tea.Cmd, bool) {
	n := len(m.st.posts)
	switch key {
	case "up", "k":
		m.st.selected = max(m.st.selected-1, 0)
		m.st.follow = false
		return m.reveal(), nil, true
	case "down", "j":
		m.st.selected = min(m.st.selected+1, max(n-1, 0))
		return m.reveal(), nil, true
	case "g", "home":
		m.st.selected, m.st.offset, m.st.follow = 0, 0, false
		return m, nil, true
	case "G", "end":
		m.st.selected, m.st.follow = max(n-1, 0), true
		return m.settle(), nil, true
	case "pgdown", "ctrl+d", "f":
		m.st.offset += max(m.streamRoom()/2, 1)
		return m.clampScroll(), nil, true
	case "pgup", "ctrl+u", "b":
		m.st.offset -= max(m.streamRoom()/2, 1)
		m.st.follow = false
		return m.clampScroll(), nil, true
	case "enter", " ", "space":
		if n == 0 {
			return m, nil, true
		}

		id := m.st.posts[m.st.selected].ID
		m.st.expanded[id] = !m.st.expanded[id]
		return m.reveal(), nil, true
	case "r":
		m.st.polling = true
		return m, loadStream(m.channelEnv(), m.st.name), true
	case "c":
		next, cmd := m.openComposer(false)
		return next, cmd, true
	case "R":
		next, cmd := m.openComposer(true)
		return next, cmd, true
	}

	return m, nil, false
}

// streamRoom is how many lines the posts get.
func (m model) streamRoom() int {
	return max(m.height-5-m.composerHeight(), 6)
}

// streamWidth is the columns a card may use.
func (m model) streamWidth() int {
	if m.width <= 0 {
		return 92
	}

	return m.width
}

// foldAt is how many body lines a long post shows before enter.
func (m model) foldAt() int {
	return max(6, min(14, m.streamRoom()-6))
}

// layout draws every post and answers the lines and where each post
// starts. Bodies come from the markdown cache, so this is string work
// only.
func (m model) layout() ([]string, []int) {
	var lines []string
	starts := make([]int, len(m.st.posts))
	index := make(map[string]int, len(m.st.posts))
	depth := make([]int, len(m.st.posts))
	now := time.Now()
	for i, p := range m.st.posts {
		index[p.ID] = i
		parent := ""
		if at, ok := index[p.ReplyTo]; ok && p.ReplyTo != "" {
			depth[i] = depth[at] + 1
			q := m.st.posts[at]
			parent = speakerName(q) + ": " + widget.Snippet(q.Text, 48)
		}

		card, _ := widget.Card(m.markdown(), toWidget(p), widget.CardOptions{
			Width: m.streamWidth(), Depth: depth[i], Selected: i == m.st.selected,
			Expanded: m.st.expanded[p.ID], Fold: m.foldAt(), Parent: parent, Now: now,
		}, m.theme)
		starts[i] = len(lines)
		lines = append(lines, card...)
		lines = append(lines, "")
	}

	return lines, starts
}

// settle pins the view to the bottom.
func (m model) settle() model {
	lines, _ := m.layout()
	m.st.offset = max(len(lines)-m.streamRoom(), 0)
	m.st.follow, m.st.unseen = true, 0
	return m
}

// reveal scrolls just enough to show the selected post's top, and as much
// of it as fits. Reaching the last post at the bottom resumes following.
func (m model) reveal() model {
	if len(m.st.posts) == 0 {
		return m
	}

	lines, starts := m.layout()
	room := m.streamRoom()
	top := starts[m.st.selected]
	end := len(lines)
	if m.st.selected+1 < len(starts) {
		end = starts[m.st.selected+1]
	}

	switch {
	case top < m.st.offset:
		m.st.offset = top
	case end > m.st.offset+room:
		m.st.offset = min(top, end-room)
	}

	return m.clampScrollWith(len(lines))
}

func (m model) clampScroll() model {
	lines, _ := m.layout()
	return m.clampScrollWith(len(lines))
}

func (m model) clampScrollWith(total int) model {
	bottom := max(total-m.streamRoom(), 0)
	m.st.offset = min(max(m.st.offset, 0), bottom)
	if m.st.offset == bottom && m.st.selected == len(m.st.posts)-1 {
		m.st.follow, m.st.unseen = true, 0
	}

	return m
}

// streamView draws the visible window of the stream.
func (m model) streamView() string {
	room := m.streamRoom()
	if len(m.st.posts) == 0 {
		note := dim.Render("  no posts yet in " + m.st.name + " · c writes the first")
		if m.st.polling {
			note = dim.Render("  reading " + m.st.name + "…")
		}

		return pad([]string{note}, room)
	}

	lines, _ := m.layout()
	start := min(m.st.offset, max(len(lines)-room, 0))
	end := min(start+room, len(lines))
	return pad(lines[start:end], room)
}

// pad fills lines to n, so what is drawn under them (the composer, the
// status bar) stays where it is.
func pad(lines []string, n int) string {
	out := append([]string(nil), lines...)
	for len(out) < n {
		out = append(out, "")
	}

	return strings.Join(out, "\n")
}

// streamStatus is the stream's line in the status bar: where the view is
// and the keys.
func (m model) streamStatus() string {
	where := "following"
	if !m.st.follow {
		where = "scrolled up"
		if m.st.unseen > 0 {
			where = fmt.Sprintf("↓ %d new · G jumps to the end", m.st.unseen)
		}
	}

	pos := ""
	if n := len(m.st.posts); n > 0 {
		pos = fmt.Sprintf("%d/%d · ", m.st.selected+1, n)
	}

	if m.st.skipped > 0 {
		where += fmt.Sprintf(" · %d not readable", m.st.skipped)
	}

	return " " + pos + where + " · c post · R reply · j/k post · enter expand · pgup/pgdn scroll · g/G ends · ? help · esc back"
}

// speakerName is the name a post goes by: its handle, else its identity.
func speakerName(p plugin.PostRow) string {
	if p.Participant != "" {
		return p.Participant
	}

	if p.Identity != "" {
		return p.Identity
	}

	return "?"
}

// toWidget is a post row as the card widget takes it.
func toWidget(p plugin.PostRow) widget.Post {
	return widget.Post{
		ID: p.ID, Pos: p.Pos, Kind: p.Kind, Handle: p.Participant, Identity: p.Identity, Session: p.Session, Via: p.Via,
		To: p.To, ReplyTo: p.ReplyTo, Text: p.Text, Stage: p.Stage, Outcome: p.Outcome, Subject: p.Subject, At: p.At,
	}
}

var (
	fallbackOnce sync.Once
	fallbackMD   *widget.Markdown
)

// markdown is the model's renderer, or a shared one for a model built
// without Run (tests).
func (m model) markdown() *widget.Markdown {
	if m.md != nil {
		return m.md
	}

	fallbackOnce.Do(func() { fallbackMD = widget.NewMarkdown(widget.Theme{Color: true, Dark: true}) })
	return fallbackMD
}
