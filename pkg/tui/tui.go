// Package tui is a k9s-style keyboard UI for parley: `parley tui`.
//
// It calls the plugin functions the CLI calls and draws the result: it
// never has a second implementation of anything the CLI does. Screens:
//
//	1 SEATS       who is on this machine and what each is doing (center.go)
//	2 CONTROLS    the handle and the optional paths (center.go)
//	3 CHANNELS    the conversations, joined and unread; enter opens one, + joins, - leaves (channels.go)
//	4 PROFILES    profiles and their keys: make, use, sign in, browse (identities.go, newprofile.go)
//	5 ACCOUNT     how this profile signs in: sign in (device code), out, organization (account.go)
//	6 ACCOUNTS    this machine as one tree, and the guides that change it (machine.go, accountsview.go)
//	  stream      one conversation, its posts rendered as markdown (stream.go);
//	              c writes a post and R a reply, through plugin.Post (compose.go)
//
// : searches and runs any parley command (palette.go), ctrl+g shows more on
// every screen (galactic.go), and ? shows every key (help.go).
//
// The widgets a screen draws with (the post card, the markdown renderer,
// the badge, the composer) live in pkg/tui/widget, so another parley UI
// can reuse them.
package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/tui/widget"
)

const streamTail = 80

type view int

const (
	viewSeats      view = iota // who is on this machine, and what each is doing
	viewControls               // the knobs: the handle, the optional paths
	viewList                   // conversations
	viewIdentities             // profiles and identities: browse the channels each one sees
	viewAccount                // how this profile signs in; sign in, out, organization (account.go)
	viewMachine                // this machine as one tree, and the guides (machine.go, accountsview.go)
	viewStream                 // one conversation: read it, post to it (stream.go, compose.go)
)

// screens is how many screens tab cycles through (the stream is not one).
const screens = 6

type model struct {
	env    plugin.Env
	who    string
	view   view
	rows   []plugin.SharedRow
	unread map[string]int64 // rows past this reader's cursor, by conversation id (channels.go)
	help   bool             // the ? overlay (help.go)
	filter string
	cursor int
	err    string
	width  int
	height int

	st        stream // the open conversation (stream.go)
	filtering bool

	theme widget.Theme     // colour or not, dark or light: read once, before the program starts
	md    *widget.Markdown // post bodies, rendered and cached

	acct Account      // what the ACCOUNT screen runs: cmd/parley's login, logout and org (account.go)
	acc  accounts     // the ACCOUNTS screen: the tree of this machine and its actions (accountsview.go)
	as   accountState // the ACCOUNT screen's own state

	composing bool                    // the composer is open under the stream (compose.go)
	comp      widget.Composer         // the open composer
	drafts    map[string]widget.Draft // each conversation's unsent post, for this run

	seats   []plugin.Seat
	ids     []idRow     // the PROFILES screen
	viewer  *plugin.Env // the identity CHANNELS browses as; nil = the session's own (identities.go)
	editing bool        // typing a handle
	handle  string      // what has been typed
	flash   string      // what just happened, said once
	reindex string      // a post's read rebuilding the channel's work, while it runs (compose.go)

	setup    Setup                   // what making a profile needs from cmd/parley (newprofile.go)
	help1    func(cmd string) string // one command's help lines
	run      Runner                  // runs parley's commands; nil = this parley (run.go)
	pal      *palette                // the open command search (palette.go)
	wiz      *wizard                 // the open new-profile questions (newprofile.go)
	aside    string                  // x asked "put this profile aside?"
	leaving  bool                    // quit when the profile's own TUI ends
	galactic bool                    // show everything (galactic.go)
}

type listMsg struct {
	rows   []plugin.SharedRow
	unread map[string]int64
	err    error
	as     string // the identity file it was read as: a list for one no longer browsed is dropped
}

func loadList(env plugin.Env) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		rows, err := plugin.ListSharedRows(ctx, env, "", "")
		if err != nil {
			return listMsg{err: err, as: env.IdentityPath}
		}

		return listMsg{rows: rows, unread: plugin.Unread(ctx, env), as: env.IdentityPath}
	}
}

type tickMsg time.Time

// tick refreshes the seats: they are files, so this costs nothing and
// keeps a board of live seats actually live.
func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m model) Init() tea.Cmd {
	m.seats = plugin.Seats(m.env)
	if m.wiz != nil || m.view == viewIdentities {
		return tick() // nothing to read the channels with yet
	}

	return tea.Batch(loadList(m.channelEnv()), tick())
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tickMsg:
		m.seats = plugin.Seats(m.env)
		return m, tick()
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.composing {
			m.fitComposer()
		}

		if m.view == viewStream && m.st.follow {
			return m.settle(), nil
		}

		return m, nil
	case ranMsg:
		if errors.Is(msg.err, errTold) {
			return m, tea.Quit
		}

		switch msg.id {
		case paletteID:
			return m.paletteRan(msg)
		case wizardID:
			return m.wizardRan(msg)
		case accountsID:
			return m.accountsRan(msg)
		}

		return m.profileRan(msg)
	case profileExitMsg:
		if errors.Is(msg.err, errTold) || (m.leaving && msg.err == nil) {
			return m, tea.Quit
		}

		m.leaving = false
		m.err = errString(msg.err)
		m.flash = "back from profile " + msg.name
		return m, nil
	case listMsg:
		if msg.as != m.channelEnv().IdentityPath {
			return m, nil
		}

		m.err = errString(msg.err)
		if msg.err == nil {
			m.rows, m.unread = msg.rows, msg.unread
		}
		if m.cursor >= len(m.visible()) {
			m.cursor = 0
		}
		return m, nil
	case streamMsg:
		return m.streamLoaded(msg)
	case streamPollMsg:
		return m.streamPolled(msg)
	case postedMsg:
		return m.posted(msg)
	case reindexMsg:
		return m.reindexed(msg)
	case signInPromptMsg:
		return m.signInPrompted(msg)
	case signInDoneMsg:
		return m.signInDone(msg)
	case orgsMsg, accountDoneMsg:
		return m.accountUpdate(msg)
	case joinedMsg:
		return m.joined(msg)
	case tea.KeyMsg:
		if m.view == viewStream && m.composing {
			return m.composeKey(msg)
		}

		if m.filtering {
			return m.filterKey(msg)
		}

		if m.editing {
			return m.handleKey(msg)
		}

		if m.pal != nil {
			return m.paletteKey(msg)
		}

		if m.wiz != nil {
			return m.wizardKey(msg)
		}

		if m.help {
			m.help = false
			if msg.Type == tea.KeyCtrlC {
				return m, tea.Quit
			}

			return m, nil
		}

		if msg.Type == tea.KeyRunes && msg.String() == "?" {
			m.help = true
			return m, nil
		}

		if m.aside != "" {
			return m.asideKey(msg)
		}

		switch msg.String() {
		case ":":
			return m.openPalette()
		case "ctrl+g":
			return m.toggleGalactic(), nil
		}

		if m.view == viewStream {
			if next, cmd, ok := m.streamKey(msg.String()); ok {
				return next, cmd
			}
		}

		if m.view == viewAccount {
			if next, cmd, ok := m.accountKey(msg); ok {
				return next, cmd
			}
		}

		if m.view == viewIdentities {
			if next, cmd, ok := m.profileKey(msg.String()); ok {
				return next, cmd
			}
		}

		if m.view == viewMachine {
			if next, cmd, ok := m.machineKey(msg); ok {
				return next, cmd
			}
		}

		switch msg.String() {
		case "1":
			m.view, m.cursor, m.flash = viewSeats, 0, ""
			m.seats = plugin.Seats(m.env)
			return m, nil
		case "2":
			m.view, m.cursor, m.flash = viewControls, 0, ""
			return m, nil
		case "3":
			m.view, m.cursor, m.flash = viewList, 0, ""
			return m, loadList(m.channelEnv())
		case "4":
			m.view, m.cursor, m.flash = viewIdentities, 0, ""
			m.ids = identityRows(m.env, m.channelEnv())
			return m, nil
		case "5":
			m.view, m.cursor, m.flash = viewAccount, 0, ""
			return m, nil
		case "6":
			return m.openMachine(), nil
		case "tab":
			m.view, m.cursor, m.flash = (m.view+1)%screens, 0, ""
			switch m.view {
			case viewSeats:
				m.seats = plugin.Seats(m.env)
			case viewIdentities:
				m.ids = identityRows(m.env, m.channelEnv())
			case viewMachine:
				return m.openMachine(), nil
			}
			return m, nil
		case "e":
			if m.view == viewControls && m.cursor == 0 {
				m.editing, m.handle, m.flash = true, plugin.Participant(m.env), ""
			}
			return m, nil
		case " ", "space":
			if m.view == viewControls && m.cursor > 0 {
				f := plugin.Features[m.cursor-1]
				// The machine's own answer, without the project file: space
				// changes the machine, so it starts from the machine.
				on := !plugin.FeatureAt(m.env, "", f.Name).On
				if _, err := plugin.SetFeature(f.Name, on); err != nil {
					m.flash = err.Error()
					return m, nil
				}

				m.env = plugin.EnvFromProcess()
				m.flash = f.Name + " is " + onOff(on) + " for this machine"
				if st := plugin.FeatureAt(m.env, workDir(), f.Name); st.Source != plugin.FromMachine {
					m.flash += "; here " + sourceWord(st.Source) + " decides, so it is " + onOff(st.On)
				}

				if f.Name == "doorbell" {
					m.flash += " — restart any `parley wait` for it to take effect"
				}
			}

			return m, nil
		case "p":
			if m.view == viewControls && m.cursor > 0 {
				f := plugin.Features[m.cursor-1]
				if !f.Project {
					m.flash = f.Name + " is for the whole machine; space changes it"
					return m, nil
				}

				dir := workDir()
				on := !plugin.FeatureAt(m.env, dir, f.Name).On
				path, _, err := plugin.SetProjectFeature(dir, f.Name, on)
				if err != nil {
					m.flash = err.Error()
					return m, nil
				}

				m.flash = f.Name + " is " + onOff(on) + " for this project (" + path + "); commit the file to share it"
				if _, forced := os.LookupEnv("PARLEY_FEATURES"); forced {
					m.flash += "; PARLEY_FEATURES still decides in this shell"
				}
			}

			return m, nil
		case "q", "ctrl+c":
			if m.view == viewStream {
				m.view = viewList
				return m, nil
			}

			return m, tea.Quit
		case "esc":
			if m.view == viewStream {
				m.view = viewList
			}
			return m, nil
		case "r":
			m.seats = plugin.Seats(m.env)
			if m.view == viewIdentities {
				m.ids = identityRows(m.env, m.channelEnv())
				return m, nil
			}
			return m, loadList(m.channelEnv())
		case "/":
			m.filtering = true
			return m, nil
		case "+", "-":
			if m.view == viewList {
				return m.joinLeave(msg.String() == "+")
			}
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor+1 < m.rowCount() {
				m.cursor++
			}
		case "enter":
			if m.view == viewIdentities {
				return m.identityEnter()
			}
			if m.view == viewList {
				vis := m.visible()
				if m.cursor >= 0 && m.cursor < len(vis) {
					return m.openStream(vis[m.cursor].Name)
				}
			}
		}
	}
	return m, nil
}

func (m model) filterKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc, tea.KeyEnter:
		m.filtering = false
		m.cursor = 0
		return m, nil
	case tea.KeyBackspace:
		if m.filter != "" {
			m.filter = m.filter[:len(m.filter)-1]
		}
	case tea.KeyRunes:
		m.filter += string(msg.Runes)
	}
	return m, nil
}

func (m model) visible() []plugin.SharedRow {
	q := strings.ToLower(m.filter)
	if q == "" {
		return m.rows
	}
	var out []plugin.SharedRow
	for _, r := range m.rows {
		if strings.Contains(strings.ToLower(r.Name+" "+r.Description+" "+r.Access), q) {
			out = append(out, r)
		}
	}
	return out
}

func (m model) View() string {
	width := m.width
	if width <= 0 {
		width = 92
	}

	body := ""
	switch {
	case m.help:
		body = m.helpView(width)
	case m.pal != nil:
		body = m.paletteView(width)
	case m.wiz != nil:
		body = m.wizardView(width)
	case m.view == viewSeats:
		if len(m.seats) == 0 {
			body = dim.Render("no sessions on this machine yet")
			break
		}

		body = seatsPanel(m.seats, m.cursor, width)
		body += "\n" + dim.Render("  a seat with no handle shows this machine's identity to everyone — press 2, then e")
	case m.view == viewControls:
		body = controlsPanel(m.env, workDir(), m.cursor, width)
		if m.editing {
			body += "\n" + amber.Render("  handle: ") + m.handle + invert.Render(" ") + dim.Render("   enter to set · esc to cancel")
		}
	case m.view == viewIdentities:
		body = identitiesPanel(m.ids, m.cursor, width)
		if m.galactic && m.cursor < len(m.ids) {
			body += profileDetail(m.ids[m.cursor], m.env, width)
		}
	case m.view == viewAccount:
		body = m.accountPanel(width)
	case m.view == viewMachine:
		body = m.acc.panel(width, m.height-4)
	case m.view == viewStream:
		body = m.streamView()
		if m.composing {
			body += "\n" + m.comp.View()
		}
	default:
		body = m.channelsPanel(width)
		if vis := m.visible(); m.galactic && m.cursor < len(vis) {
			body += channelDetail(vis[m.cursor], width)
		}
	}

	return m.chrome(width) + "\n" + body + "\n" + m.statusBar(width)
}

// chrome is the title rule: what this is, who is at it, and which screen
// is in front — the retro part, and it earns its space by saying where
// you are without a menu.
func (m model) chrome(width int) string {
	title := amber.Render("▛▀▘ PARLEY COMMAND")
	if m.galactic {
		title = amber.Render("✦ · ˚ PARLEY GALACTIC ˚ · ✦")
	}

	if m.who != "" {
		title += dim.Render(" · " + m.who)
	}

	if as := m.viewingAs(); as != "" && (m.view == viewList || m.view == viewStream) {
		title += amber.Render(" · channels as " + as)
	}
	if m.view == viewStream && m.st.name != "" {
		title += dim.Render(" · " + m.st.name)
	}

	// Too narrow for every tab's name: the others go by number only, so
	// the screen in front is still named and every tab still shows.
	line := title + "  " + m.tabs(false)
	if xansi.StringWidth(line) > width && width > 0 {
		line = xansi.Truncate(title+"  "+m.tabs(true), width, "…")
	}

	return line + "\n" + rule.Render(strings.Repeat("━", max(20, min(width, 120))))
}

// tabs is the screen tabs, the one in front lit; short names the others
// by number only.
func (m model) tabs(short bool) string {
	names := []string{"SEATS", "CONTROLS", "CHANNELS", "PROFILES", "ACCOUNT", "ACCOUNTS"}
	var rendered []string
	for i, name := range names {
		label := fmt.Sprintf("%d %s", i+1, name)
		if view(i) == m.view || (m.view == viewStream && i == 2) {
			rendered = append(rendered, invert.Render(" "+label+" "))
			continue
		}

		if short {
			label = fmt.Sprint(i + 1)
		}

		rendered = append(rendered, dim.Render(" "+label+" "))
	}

	return strings.Join(rendered, "")
}

// statusBar says what just happened, or what the keys do.
func (m model) statusBar(width int) string {
	if m.pal != nil || m.wiz != nil {
		keys := ""
		if m.wiz != nil {
			keys = m.wizardStatus()
		}

		if m.pal != nil {
			keys = m.paletteStatus()
		}

		return rule.Render(strings.Repeat("─", max(20, min(width, 120)))) + "\n" + dim.Render(xansi.Truncate(keys, width, "…"))
	}

	if m.err != "" {
		return rule.Render(strings.Repeat("─", max(20, min(width, 120)))) + "\n" + amber.Render(xansi.Truncate(" "+m.err, width, "…"))
	}

	if m.aside != "" {
		return rule.Render(strings.Repeat("─", max(20, min(width, 120)))) + "\n" + amber.Render(" put "+m.aside+" aside? Its files are kept; projects pinned to it need another one. y does it, any other key does not")
	}

	if m.reindex != "" {
		return rule.Render(strings.Repeat("─", max(20, min(width, 120)))) + "\n" + amber.Render(xansi.Truncate(" "+m.reindex, width, "…"))
	}

	if m.flash != "" {
		return rule.Render(strings.Repeat("─", max(20, min(width, 120)))) + "\n" + green.Render(xansi.Truncate(" ✓ "+m.flash, width, "…"))
	}

	keys := " : commands · tab/1-6 screens · j/k move · r refresh · ? help · q quit"
	switch {
	case m.filtering:
		keys = " /" + m.filter + "█"
	case m.editing:
		keys = " typing a handle · enter to set · esc to cancel"
	case m.view == viewControls:
		keys = " space: machine · p: project · e edits the handle · tab/1-5 screens · ? help · q quit"
	case m.view == viewList:
		keys = " enter opens · + join · - leave · / filters · : commands · tab/1-5 screens · ? help · q quit"
	case m.view == viewIdentities:
		keys = " n new · enter opens · l sign in · u use on this machine · x put aside · : commands · ? help · q quit"
	case m.view == viewStream:
		keys = m.streamStatus()
	case m.view == viewAccount && m.as.busy != "":
		keys = " " + m.as.busy
	case m.view == viewMachine:
		keys = " ↑/↓ move · enter does it, with the terminal · r reads the tree again · tab/1-6 screens · ? help · q quit"
	case m.view == viewAccount && plugin.UsesOIDC(m.env):
		keys = " l sign in · x sign out · o organizations · tab/1-5 screens · ? help · q quit"
	}

	return rule.Render(strings.Repeat("─", max(20, min(width, 120)))) + "\n" + dim.Render(xansi.Truncate(keys, width, "…"))
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// opening is the first screen: the questions on a machine with no profile,
// the profiles when none of them is chosen, else the seats.
func (m model) opening() model {
	switch {
	case firstRun(m.env):
		return m.newProfile(true)
	case !HasProfile(m.env):
		m.view, m.ids = viewIdentities, identityRows(m.env, m.env)
		m.flash = "no profile is chosen here: enter opens one, u uses it for this machine"
	case plugin.UsesOIDC(m.env) && plugin.Username(m.env) == "":
		m.view, m.ids = viewIdentities, identityRows(m.env, m.env)
		m.flash = "you are not signed in: press l to sign in"
	}

	return m
}

// Run starts the TUI, acting as env. acct is what the ACCOUNT screen runs
// (cmd/parley's login, logout and org), and setup what making a profile
// needs. Needs a real terminal. On a machine with no profile it opens with
// the questions that make one.
func Run(env plugin.Env, acct Account, setup Setup) error {
	who := plugin.Username(env)
	if who == "" && hasKey(env.IdentityPath) {
		who = env.IdentityPath
	}

	// The theme is read before the program owns the terminal: asking the
	// background colour reads stdin.
	theme := widget.DetectTheme()
	m := model{env: env, who: who, theme: theme, md: widget.NewMarkdown(theme), acct: acct, setup: setup, help1: setup.Help, galactic: galacticOn()}
	p := tea.NewProgram(m.opening(), tea.WithAltScreen())
	_, err := p.Run()
	return err
}
