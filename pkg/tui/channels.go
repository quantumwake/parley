package tui

// channels.go — the CHANNELS screen: every conversation in the tenant,
// whether this reader follows it, and how much it has not read.
//
// + joins the conversation under the cursor and - leaves it, through
// plugin.Join and plugin.Leave: what `parley join <name>` and `parley
// leave <name>` do, as the TUI's acting identity. Like posting, they are
// refused while the channels are browsed as another identity.
//
// The unread count is what `parley subscriptions` shows (plugin.Unread):
// the rows past this reader's cursor. Reading in the TUI is a peek and
// does not move it.

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/quantumwake/parley/pkg/plugin"
)

// joinedMsg is a join's or a leave's result.
type joinedMsg struct {
	out string
	err error
}

// joinLeave runs Join (join true) or Leave on the channel under the
// cursor.
func (m model) joinLeave(join bool) (tea.Model, tea.Cmd) {
	vis := m.visible()
	if m.cursor < 0 || m.cursor >= len(vis) {
		return m, nil
	}

	if m.viewer != nil {
		m.flash = "browsing as " + m.viewingAs() + "; joins and leaves are this session's. Return to it on PROFILES (enter on the * row)"
		return m, nil
	}

	name, env := vis[m.cursor].Name, m.env
	m.flash, m.err = "", ""
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var out bytes.Buffer
		if join {
			err := plugin.Join(ctx, env, name, "full", "all", "", &out)
			return joinedMsg{out: firstLine(out.String()), err: err}
		}

		err := plugin.Leave(env, name, &out)
		return joinedMsg{out: firstLine(out.String()), err: err}
	}
}

// joined takes a join's or a leave's result and reads the list again.
func (m model) joined(msg joinedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.err = msg.err.Error()
		return m, nil
	}

	m.flash = msg.out
	return m, loadList(m.channelEnv())
}

// channelsPanel draws the CHANNELS screen.
func (m model) channelsPanel(width int) string {
	vis := m.visible()
	if len(vis) == 0 {
		return dim.Render("  no conversations")
	}

	var b strings.Builder
	b.WriteString(dim.Render("  "+cellPlain("NAME", 26)+cellPlain("JOINED", 8)+cellPlain("UNREAD", 8)+cellPlain("ACCESS", 9)+"DESCRIPTION") + "\n")
	for i, r := range vis {
		joined, jstyle := "—", dim
		if r.Subscribed != "" && r.Subscribed != "-" {
			joined, jstyle = r.Subscribed, green
		}

		unread, ustyle := "·", dim
		if n, ok := m.unread[r.ID]; ok && n > 0 {
			unread, ustyle = fmt.Sprint(n), amber
		}

		marker := "  "
		if i == m.cursor {
			marker = invert.Render("▶") + " "
		}

		desc := cellPlain(r.Description, max(boxInner(width)-2-26-8-8-9, 10))
		b.WriteString(marker + cell(bright, r.Name, 26) + cell(jstyle, joined, 8) + cell(ustyle, unread, 8) + cell(dim, r.Access, 9) + dim.Render(desc) + "\n")
	}

	return b.String()
}

func firstLine(s string) string {
	return strings.TrimSpace(strings.SplitN(strings.TrimSpace(s), "\n", 2)[0])
}
