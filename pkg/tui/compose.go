package tui

// compose.go — posting from the stream.
//
// Decision, 2026-12-05: the TUI can post to a channel, not only read.
//
// c opens the composer (widget.Composer) under the stream; R opens it as
// a reply to the post under the cursor. ctrl+s sends. The send is
// plugin.Post, the function `parley post` calls, with the same options
// the CLI passes for the same fields, as the identity the TUI was started
// as (plugin.ActingEnv: pins included). So a post from here is checked
// exactly as one from the shell: the kind's required fields, the work
// rules (a move replies to the claim it moves, a close names its
// outcome) and the board's stage gates. Nothing is checked twice or
// differently here.
//
// A refused send shows its error under the editor and keeps the draft.
// Each conversation keeps its own draft for as long as the TUI runs.
//
// Posting always speaks as the TUI's acting identity. While the channels
// are browsed as another identity (the IDENTITIES screen), composing is
// refused rather than posting under a name the screen does not show.

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/tui/widget"
)

// postedMsg is a send's result: what plugin.Post printed, or its refusal.
type postedMsg struct {
	name  string
	draft widget.Draft
	out   string
	err   error
}

// sendPost posts d to conversation name as env, through plugin.Post. A
// claim, move or close reads the channel's work first. When that read
// rebuilds the work from the channel's posts, its reports come first, as
// reindexMsg for the status line; postedMsg is always the last message.
// The post runs on its own goroutine, so input is never blocked.
func sendPost(env plugin.Env, name string, d widget.Draft) tea.Cmd {
	msgs := make(chan tea.Msg, 16)
	env.Reindex = func(e plugin.ReindexEvent) {
		// Never block the fold: a dropped report is replaced by the next
		// one, and postedMsg clears the line whatever was dropped.
		select {
		case msgs <- reindexMsg{e: e}:
		default:
		}
	}

	var once sync.Once
	var next tea.Cmd
	next = func() tea.Msg {
		once.Do(func() {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				var out bytes.Buffer
				err := plugin.Post(ctx, env, name, d.Kind, d.Text, "", d.ReplyTo, nil, &out, draftOptions(d)...)
				msgs <- postedMsg{name: name, draft: d, out: out.String(), err: err}
			}()
		})

		msg := <-msgs
		if r, ok := msg.(reindexMsg); ok {
			r.next = next
			return r
		}

		return msg
	}

	return next
}

// reindexMsg is one report on a post's read rebuilding the channel's
// work, and the command that waits for the post's next message.
type reindexMsg struct {
	e    plugin.ReindexEvent
	next tea.Cmd
}

// reindexed shows a rebuild's progress in the status line and clears it
// when the rebuild is done; postedMsg clears it too.
func (m model) reindexed(msg reindexMsg) (tea.Model, tea.Cmd) {
	m.reindex = plugin.ReindexProgressLine(msg.e)
	if msg.e.Phase == plugin.ReindexDone {
		m.reindex = ""
	}

	return m, msg.next
}

// draftOptions are the options `parley post` passes for the fields a
// draft carries (cmd/parley's cmdConversation): outcome, subject, stage,
// and a move's evidence, which the CLI passes through WithLodestar.
func draftOptions(d widget.Draft) []plugin.PostOption {
	return []plugin.PostOption{
		plugin.WithOutcome(d.Outcome),
		plugin.WithSubject(d.Subject),
		plugin.WithStage(d.Stage, ""),
		plugin.WithLodestar("", "", "", "", "", "", "", d.Evidence, "", "", "", "", "", ""),
	}
}

// openComposer opens the composer on the stream's draft; reply makes it
// answer the post under the cursor.
func (m model) openComposer(reply bool) (tea.Model, tea.Cmd) {
	if m.viewer != nil {
		m.flash = "browsing as " + m.viewingAs() + "; posts go out as " + m.author() + ". Return to it on IDENTITIES (enter on the * row) to post"
		return m, nil
	}

	if m.drafts == nil {
		m.drafts = map[string]widget.Draft{}
	}

	d := m.drafts[m.st.name]
	if reply && len(m.st.posts) > 0 {
		p := m.st.posts[m.st.selected]
		d.ReplyTo, d.ReplyLabel = p.ID, speakerName(p)+": "+widget.Snippet(p.Text, 40)
	}

	m.flash, m.err = "", ""
	m.comp = widget.NewComposer(m.theme, d)
	m.comp.SetAuthor(m.author())
	m.composing = true
	m.fitComposer()
	return m.settleIfFollowing(), nil
}

// composeKey is a key while the composer is open: everything goes to it
// but ctrl+c.
func (m model) composeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.Type == tea.KeyCtrlC {
		return m, tea.Quit
	}

	comp, cmd, act := m.comp.Update(msg)
	m.comp = comp
	m.keepDraft()
	switch act {
	case widget.ActionClose:
		m.composing = false
		return m.settleIfFollowing(), cmd
	case widget.ActionSend:
		return m.send()
	}

	return m, cmd
}

// send posts the composer's draft. An empty body is refused here, as the
// CLI refuses a post with no text before it reaches plugin.Post.
func (m model) send() (tea.Model, tea.Cmd) {
	d := m.comp.Draft()
	if strings.TrimSpace(d.Text) == "" {
		m.comp.SetError("the post is empty: write something first")
		return m, nil
	}

	m.comp.SetSending(true)
	return m, sendPost(m.env, m.st.name, d)
}

// posted takes a send's result: on success the draft is gone and the
// stream shows the post; on a refusal the error is under the editor and
// the draft is exactly as it was.
func (m model) posted(msg postedMsg) (tea.Model, tea.Cmd) {
	m.reindex = ""
	if msg.err != nil {
		if m.drafts == nil {
			m.drafts = map[string]widget.Draft{}
		}

		m.drafts[msg.name] = msg.draft
		if m.composing && m.st.name == msg.name {
			m.comp.SetError(postError(msg.err))
		}

		return m, nil
	}

	delete(m.drafts, msg.name)
	m.flash = strings.TrimSpace(strings.ReplaceAll(strings.TrimSpace(msg.out), "\n", " · "))
	if m.st.name != msg.name {
		return m, nil
	}

	m.composing = false
	m.st.follow = true
	if m.st.polling {
		return m, nil
	}

	m.st.polling = true
	return m, pollStream(m.channelEnv(), m.st.name, m.st.next)
}

// postError is a refusal in one paragraph: plugin.Post's errors are
// already written for a person.
func postError(err error) string {
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		var parts []string
		for _, e := range joined.Unwrap() {
			parts = append(parts, e.Error())
		}

		return strings.Join(parts, "; ")
	}

	return err.Error()
}

// keepDraft saves the composer's draft for its conversation.
func (m model) keepDraft() {
	if m.drafts == nil {
		return
	}

	d := m.comp.Draft()
	if d.Empty() && d.ReplyTo == "" {
		delete(m.drafts, m.st.name)
		return
	}

	m.drafts[m.st.name] = d
}

// fitComposer sizes the composer to the terminal: a fifth of the rows for
// the body, three at least, eight at most.
func (m *model) fitComposer() {
	m.comp.SetSize(m.streamWidth(), min(max(m.height/5, 3), 8))
}

// composerHeight is the lines the composer takes below the stream.
func (m model) composerHeight() int {
	if !m.composing {
		return 0
	}

	return m.comp.Height()
}

// settleIfFollowing keeps the newest post in view when the stream area
// shrinks or grows under a following view.
func (m model) settleIfFollowing() model {
	if !m.st.follow {
		return m.clampScroll()
	}

	return m.settle()
}

// author is who a post to the open conversation goes out as: the
// identity, and the handle it speaks under there (the one plugin.Post
// stamps) when it has one.
func (m model) author() string {
	who := plugin.Username(m.env)
	if who == "" {
		who = plugin.IdentityName(m.env)
	}

	h := plugin.Participant(m.env)
	for _, r := range m.rows {
		if r.Name == m.st.name {
			h = plugin.ParticipantFor(m.env, r.ID)
			break
		}
	}

	if h == "" {
		return who
	}

	return h + " (" + who + ")"
}
