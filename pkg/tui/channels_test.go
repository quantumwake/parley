package tui

import (
	"bytes"
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/plugin"
)

// The channel list says which conversations this reader follows and how
// much of each it has not read; + joins and - leaves through plugin.Join
// and plugin.Leave, as the acting identity.
func TestChannelsShowJoinedAndUnreadAndJoinAndLeave(t *testing.T) {
	alice, bob := postWorld(t)
	ctx := context.Background()
	var out bytes.Buffer
	if err := plugin.CreateShared(ctx, alice, "design", "design reviews", nil, &out); err != nil {
		t.Fatal(err)
	}

	for _, text := range []string{"one", "two"} {
		if err := plugin.Post(ctx, alice, "platform", "comment", text, "", "", nil, &out); err != nil {
			t.Fatal(err)
		}
	}

	m := model{env: bob, view: viewList, width: 120, height: 30}
	m = run(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	row := func(name string) string {
		for _, l := range strings.Split(xansi.Strip(m.View()), "\n") {
			if strings.Contains(l, name+" ") {
				return strings.Join(strings.Fields(l), " ")
			}
		}

		t.Fatalf("no row for %s:\n%s", name, xansi.Strip(m.View()))
		return ""
	}

	if got := row("platform"); !strings.Contains(got, "platform full 2") {
		t.Fatalf("platform: %q", got)
	}

	if got := row("design"); !strings.Contains(got, "design — ·") {
		t.Fatalf("design: %q", got)
	}

	m.cursor = indexOfRow(t, m, "design")
	m = run(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("+")})
	if !strings.Contains(m.flash, "subscribed to design") || !strings.Contains(row("design"), "design full") {
		t.Fatalf("after +: flash %q, row %q", m.flash, row("design"))
	}

	m.cursor = indexOfRow(t, m, "design")
	m = run(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("-")})
	if m.flash != "left design" || !strings.Contains(row("design"), "design —") {
		t.Fatalf("after -: flash %q, row %q", m.flash, row("design"))
	}

	m.viewer = &alice
	if next := run(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("+")}); !strings.Contains(next.flash, "joins and leaves are this session's") {
		t.Fatalf("a join while browsing as another identity: %q", next.flash)
	}
}

func indexOfRow(t *testing.T, m model, name string) int {
	t.Helper()
	for i, r := range m.visible() {
		if r.Name == name {
			return i
		}
	}

	t.Fatalf("no row %s", name)
	return -1
}

// ? shows the keys, the screen in front first; any key closes it.
func TestHelpShowsTheKeysAndAnyKeyClosesIt(t *testing.T) {
	m := model{view: viewStream, width: 100, height: 60}
	m.st = stream{name: "platform", expanded: map[string]bool{}}
	m = run(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("?")})
	view := xansi.Strip(m.View())
	first := strings.Index(view, "a conversation")
	for _, want := range []string{"KEYS", "R", "reply to the post under the cursor", "ctrl+s", "writing a post", "1 CHANNELS", "+ · -", "2 ACCOUNTS"} {
		if !strings.Contains(view, want) {
			t.Fatalf("the help does not say %q:\n%s", want, view)
		}
	}

	if first < 0 || first > strings.Index(view, "\n  1 CHANNELS\n") {
		t.Fatalf("the stream's keys are not first:\n%s", view)
	}

	m = run(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	if m.help || strings.Contains(xansi.Strip(m.View()), "KEYS") {
		t.Fatal("a key did not close the help")
	}
}
