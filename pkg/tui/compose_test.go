package tui

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/tui/widget"
)

func init() {
	// run executes the commands an update returns, the poll timer among
	// them: a tick is not a test's to wait for.
	streamPoll = time.Millisecond
}

// postWorld is a file store with a conversation "platform" that alice
// created and posted in, and bob's env: the identity this TUI acts as.
func postWorld(t *testing.T) (alice, bob plugin.Env) {
	t.Helper()
	t.Setenv("STATEFS_AI_STORE", "file:"+t.TempDir())
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	mk := func(user string) plugin.Env {
		dir := t.TempDir()
		f, _ := identityfile.Generate(user)
		if err := identityfile.Write(filepath.Join(dir, "identity"), f); err != nil {
			t.Fatal(err)
		}

		return plugin.Env{DataDir: dir, IdentityPath: filepath.Join(dir, "identity")}
	}

	ctx := context.Background()
	alice, bob = mk("alice"), mk("bob")
	var out bytes.Buffer
	if err := plugin.CreateShared(ctx, alice, "platform", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if err := plugin.Post(ctx, alice, "platform", "question", "who owns the migrate race?", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if err := plugin.Join(ctx, bob, "platform", "full", "all", "fixer", &out); err != nil {
		t.Fatal(err)
	}

	return alice, bob
}

// run applies msg, then runs every command it returns (and theirs) that
// answers at once, the way bubbletea would, skipping timers.
func run(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	next, cmd := m.Update(msg)
	m = next.(model)
	for cmd != nil {
		out := cmd()
		switch out.(type) {
		case nil, streamPollMsg, tickMsg:
			return m
		}

		if _, ok := out.(tea.BatchMsg); ok {
			return m
		}

		next, cmd = m.Update(out)
		m = next.(model)
	}

	return m
}

func typed(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

// openOn is a model acting as env with the stream of "platform" loaded.
func openOn(t *testing.T, env plugin.Env) model {
	t.Helper()
	theme := widget.Theme{Color: true, Dark: true}
	m := model{env: env, width: 100, height: 30, view: viewList, theme: theme, md: widget.NewMarkdown(theme)}
	m.rows, _ = plugin.ListSharedRows(context.Background(), env, "", "")
	next, cmd := m.openStream("platform")
	m = next.(model)
	next, _ = m.Update(cmd())
	return next.(model)
}

func lastPost(t *testing.T, env plugin.Env) plugin.PostRow {
	t.Helper()
	posts, _, err := plugin.ReadPosts(context.Background(), env, "platform", -1, 10)
	if err != nil || len(posts) == 0 {
		t.Fatalf("read back: %v, %d posts", err, len(posts))
	}

	return posts[len(posts)-1]
}

// The composer posts through plugin.Post as the identity the TUI acts
// as, under the handle it joined with, and the stream then shows it.
func TestTheComposerPostsAsTheActingIdentity(t *testing.T) {
	alice, bob := postWorld(t)
	m := openOn(t, bob)
	m = run(t, m, typed("c"))
	if !m.composing {
		t.Fatal("c did not open the composer")
	}

	if !strings.Contains(xansi.Strip(m.View()), "as fixer (bob)") {
		t.Fatalf("the composer does not say who it posts as:\n%s", xansi.Strip(m.View()))
	}

	m = run(t, m, typed("the race is in **Wait**"))
	m = run(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	m = run(t, m, typed("- one cause"))
	m = run(t, m, tea.KeyMsg{Type: tea.KeyCtrlS})

	got := lastPost(t, alice)
	if got.Identity != "bob" || got.Participant != "fixer" || got.Kind != "comment" || got.Text != "the race is in **Wait**\n- one cause" {
		t.Fatalf("posted %+v", got)
	}

	if m.composing || len(m.drafts) != 0 || !strings.Contains(m.flash, "posted post.comment to platform") {
		t.Fatalf("after a send: composing %v, drafts %v, flash %q", m.composing, m.drafts, m.flash)
	}

	if last := m.st.posts[len(m.st.posts)-1]; last.ID != got.ID {
		t.Fatalf("the stream does not show the new post: last is %q", last.Text)
	}
}

// R answers the post under the cursor: the post's reply-to is its id.
func TestReplySetsReplyTo(t *testing.T) {
	alice, bob := postWorld(t)
	m := openOn(t, bob)
	question := m.st.posts[m.st.selected]
	m = run(t, m, typed("R"))
	if !strings.Contains(xansi.Strip(m.View()), "reply to alice: who owns the migrate race?") {
		t.Fatalf("the composer does not say what it answers:\n%s", xansi.Strip(m.View()))
	}

	m = run(t, m, tea.KeyMsg{Type: tea.KeyCtrlT}) // question
	m = run(t, m, tea.KeyMsg{Type: tea.KeyCtrlT}) // answer
	m = run(t, m, typed("I do"))
	m = run(t, m, tea.KeyMsg{Type: tea.KeyCtrlS})

	got := lastPost(t, alice)
	if got.ReplyTo != question.ID || got.Kind != "answer" || got.Text != "I do" {
		t.Fatalf("the reply: %+v (question %s)", got, question.ID)
	}
}

// A refused send shows the refusal, and the draft survives it: still in
// the editor, still there after the composer is closed and opened again.
func TestADraftSurvivesARefusal(t *testing.T) {
	alice, bob := postWorld(t)
	m := openOn(t, bob)
	m = run(t, m, typed("c"))
	for range 7 { // comment → move
		m = run(t, m, tea.KeyMsg{Type: tea.KeyCtrlT})
	}

	if d := m.comp.Draft(); d.Kind != "move" {
		t.Fatalf("kind %q", d.Kind)
	}

	m = run(t, m, typed("moving it on"))
	m = run(t, m, tea.KeyMsg{Type: tea.KeyCtrlS})
	view := xansi.Strip(m.View())
	if !strings.Contains(view, "✗ post move:") {
		t.Fatalf("the refusal is not shown:\n%s", view)
	}

	if d := m.comp.Draft(); d.Text != "moving it on" || d.Kind != "move" || !m.composing {
		t.Fatalf("the draft after a refusal: %+v, composing %v", d, m.composing)
	}

	if got := lastPost(t, alice); got.Kind == "move" {
		t.Fatal("a refused move was posted")
	}

	m = run(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	m = run(t, m, tea.KeyMsg{Type: tea.KeyEsc}) // back to the channels
	m = run(t, m, tea.KeyMsg{Type: tea.KeyEnter})
	m = run(t, m, typed("c"))
	if d := m.comp.Draft(); d.Text != "moving it on" || d.Kind != "move" {
		t.Fatalf("the draft after leaving and coming back: %+v", d)
	}
}

// An empty post is refused before it is sent, as the CLI refuses one.
func TestAnEmptyPostIsNotSent(t *testing.T) {
	alice, bob := postWorld(t)
	m := openOn(t, bob)
	before := lastPost(t, alice)
	m = run(t, m, typed("c"))
	m = run(t, m, tea.KeyMsg{Type: tea.KeyCtrlS})
	if got := lastPost(t, alice); got.ID != before.ID {
		t.Fatal("an empty post was sent")
	}

	if !strings.Contains(xansi.Strip(m.View()), "the post is empty") {
		t.Fatalf("no refusal shown:\n%s", xansi.Strip(m.View()))
	}
}

// Each conversation keeps its own draft for the run.
func TestDraftsAreKeptPerConversation(t *testing.T) {
	_, bob := postWorld(t)
	m := openOn(t, bob)
	m = run(t, m, typed("c"))
	m = run(t, m, typed("for platform"))
	m = run(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	m.st.name = "other"
	m = run(t, m, typed("c"))
	if d := m.comp.Draft(); d.Text != "" {
		t.Fatalf("another conversation opened with %q", d.Text)
	}

	if m.drafts["platform"].Text != "for platform" {
		t.Fatalf("drafts %+v", m.drafts)
	}
}

// While the channels are browsed as another identity, the composer does
// not open: a post would go out under a name the screen does not show.
func TestNoComposingWhileBrowsingAsAnotherIdentity(t *testing.T) {
	alice, bob := postWorld(t)
	m := openOn(t, bob)
	m.viewer = &alice
	m = run(t, m, typed("c"))
	if m.composing || !strings.Contains(m.flash, "posts go out as") {
		t.Fatalf("composing %v, flash %q", m.composing, m.flash)
	}
}

// A claim reads the channel's work before it posts. With no local index
// that read rebuilds the work from the channel, and its reports reach the
// status line before the post's result, which clears it.
func TestAPostsReindexShowsInTheStatusLine(t *testing.T) {
	alice, bob := postWorld(t)
	question := lastPost(t, alice)
	m := openOn(t, bob)

	cmd := sendPost(m.env, "platform", widget.Draft{Kind: "claim", Text: "mine", ReplyTo: question.ID})
	var reports []reindexMsg
	for cmd != nil {
		switch msg := cmd().(type) {
		case reindexMsg:
			reports = append(reports, msg)
			next, c := m.reindexed(msg)
			m, cmd = next.(model), c
			if msg.e.Phase == plugin.ReindexStart && !strings.Contains(m.statusBar(100), "reindexing work in platform…") {
				t.Fatalf("the status line does not show the rebuild: %q", m.statusBar(100))
			}
		case postedMsg:
			if msg.err != nil {
				t.Fatal(msg.err)
			}
			next, _ := m.posted(msg)
			m, cmd = next.(model), nil
		default:
			t.Fatalf("unexpected message %T", msg)
		}
	}

	if len(reports) == 0 || reports[0].e.Phase != plugin.ReindexStart || reports[0].e.Reason == "" {
		t.Fatalf("a rebuild from scratch is reported first: %+v", reports)
	}

	if m.reindex != "" || strings.Contains(m.statusBar(100), "reindexing") {
		t.Fatalf("the post's result clears the line: %q", m.statusBar(100))
	}
}
