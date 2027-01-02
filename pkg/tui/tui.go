// Package tui is a k9s-style keyboard UI for parley: `parley tui`.
//
// It calls the plugin functions the CLI calls and draws the result: it
// never has a second implementation of anything the CLI does. Screens:
//
//	1 CHANNELS    the conversations, joined and unread; enter opens one, + joins, - leaves (channels.go)
//	  stream      one conversation, its posts rendered as markdown (stream.go);
//	              c writes a post and R a reply, through plugin.Post (compose.go)
//	2 ACCOUNTS    the profiles and their keys, the live sessions, the sign-in of the one
//	              in use, the names: make, use, sign in and out, organizations, who acts
//	              (identities.go, account.go, newprofile.go)
//	3 SESSIONS    who is on this machine and what each is doing (center.go)
//	4 SETTINGS    the name, the features and the gates (settings.go)
//
// Each part of a screen is in a box (frame.go).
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
	viewIdentities             // ACCOUNTS: profiles, keys, the sign-in, the names (identities.go, account.go)
	viewStream                 // one conversation: read it, post to it (stream.go, compose.go)
)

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

	acct    Account            // what the Sign-in box runs: cmd/parley's login, logout and org (account.go)
	as      accountState       // the Sign-in box's own state
	mach    plugin.MachineView // the ACCOUNTS tab's machine: live sessions and names (machine read off the loop)
	machGen int                // the reading loop of the ACCOUNTS tab: a newer one ends the older

	composing bool                    // the composer is open under the stream (compose.go)
	comp      widget.Composer         // the open composer
	drafts    map[string]widget.Draft // each conversation's unsent post, for this run

	seats   []plugin.Seat
	ids     []idRow     // the ACCOUNTS tab
	viewer  *plugin.Env // the identity CHANNELS browses as; nil = the session's own (identities.go)
	editing bool        // typing a name
	handle  string      // what has been typed
	flash   string      // what just happened, said once

	top       int  // the first line of the settings list that shows (settings.go)
	guideOpen bool // the whole guide of a setting is in front
	guideTop  int  // its first line that shows

	reindex string // a post's read rebuilding the channel's work, while it runs (compose.go)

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
	if m.view == viewIdentities {
		return tea.Batch(tick(), readMachine(m.machGen)) // nothing to read the channels with yet
	}

	if m.wiz != nil {
		return tick()
	}

	return tea.Batch(loadList(m.channelEnv()), tick())
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tickMsg:
		m.seats = plugin.Seats(m.env)
		return m, tick()
	case machineMsg:
		return m.machineRead(msg)
	case machineDueMsg:
		if msg.gen == m.machGen && m.view == viewIdentities {
			return m, readMachine(msg.gen)
		}

		return m, nil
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
		}

		next, cmd := m.profileRan(msg)
		return next, tea.Batch(cmd, readMachine(onceMachine))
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
		next, cmd := m.accountUpdate(msg)
		return next, tea.Batch(cmd, readMachine(onceMachine))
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

		if m.view == viewIdentities {
			if next, cmd, ok := m.accountsKey(msg); ok {
				return next, cmd
			}
		}

		if m.view == viewControls && m.guideOpen {
			if next, ok := m.guideKey(msg); ok {
				return next, nil
			}
		}

		switch msg.String() {
		case "1", "2", "3", "4":
			return m.goTab(int(msg.String()[0] - '1'))
		case "tab":
			return m.goTab((tabOf(m.view) + 1) % len(tabOrder))
		case "e":
			if m.view == viewControls && m.cursor == 0 {
				m.editing, m.handle, m.flash = true, plugin.Participant(m.env), ""
				m.guideOpen = false // the name is typed in the list
			}
			return m, nil
		case " ", "space":
			if m.view == viewControls && m.cursor > len(plugin.Features) {
				return m.toggleGate(m.cursor - 1 - len(plugin.Features)), nil
			}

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
			if m.view == viewControls && m.cursor > len(plugin.Features) {
				m.flash = "a gate is for the whole machine; space changes it"
				return m, nil
			}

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
				m = m.readAccounts()
				return m, readMachine(onceMachine)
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

			if m.view == viewControls {
				return m.settingsMoved(), nil
			}
		case "down", "j":
			if m.cursor+1 < m.rowCount() {
				m.cursor++
			}

			if m.view == viewControls {
				return m.settingsMoved(), nil
			}
		case "enter":
			if m.view == viewControls {
				m.guideOpen, m.guideTop = true, 0
				return m, nil
			}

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
			body = box("Sessions on this machine", "", dim.Render("  no sessions on this machine yet"), width)
			break
		}

		body = box("Sessions on this machine", seatsHint(m.seats), seatsPanel(m.seats, m.cursor, width)+"\n"+
			dim.Render("  a session with no name posts as this machine's identity: 4, then e"), width)
	case m.view == viewControls:
		body = m.settingsScreen(workDir(), width)
	case m.view == viewIdentities:
		body = m.accountsScreen(width)
		if m.galactic && m.cursor < len(m.ids) && !m.as.orgsOpen {
			body += profileDetail(m.ids[m.cursor], m.env, width)
		}
	case m.view == viewStream:
		body = m.streamView()
		if m.composing {
			body += "\n" + m.comp.View()
		}
	default:
		hint := "what you can read, joined and new"
		if as := m.viewingAs(); as != "" {
			hint = "as " + as + ", in this TUI only"
		}

		if m.filter != "" {
			hint += " · filter: " + m.filter
		}

		body = box("Channels", hint, m.channelsPanel(width), width)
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
	var rendered []string
	for i, name := range tabNames {
		label := fmt.Sprintf("%d %s", i+1, name)
		if i == tabOf(m.view) {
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

	keys := " : commands · tab/1-4 tabs · j/k move · r refresh · ? help · q quit"
	switch {
	case m.filtering:
		keys = " /" + m.filter + "█"
	case m.editing:
		keys = " typing a name · enter to set · esc to cancel"
	case m.view == viewControls && m.guideOpen:
		keys = " j/k scroll · space on/off · esc goes back"
	case m.view == viewControls:
		keys = " space on/off · p for this project · enter: more · e edits the name · ? help · q quit"
	case m.view == viewList:
		keys = " enter opens · + join · - leave · / filters · : commands · ? help · q quit"
	case m.view == viewIdentities && m.as.busy != "":
		keys = " " + m.as.busy
	case m.view == viewIdentities && m.as.orgsOpen:
		keys = " j/k move · enter uses the organization · esc closes"
	case m.view == viewIdentities:
		keys = " the keys are in the box above · : commands · tab/1-4 tabs · ? help · q quit"
	case m.view == viewStream:
		keys = m.streamStatus()
	}

	return rule.Render(strings.Repeat("─", max(20, min(width, 120)))) + "\n" + dim.Render(xansi.Truncate(keys, width, "…"))
}

// goTab puts tab i in front, with what it shows read again.
func (m model) goTab(i int) (tea.Model, tea.Cmd) {
	m.view, m.cursor, m.flash = tabOrder[i], 0, ""
	m.top, m.guideOpen = 0, false
	switch m.view {
	case viewSeats:
		m.seats = plugin.Seats(m.env)
	case viewIdentities:
		m = m.readAccounts()
		m.machGen++
		return m, readMachine(m.machGen)
	case viewList:
		return m, loadList(m.channelEnv())
	}

	return m, nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// opening is the first screen: the questions on a machine with no profile,
// the profiles when none of them is chosen, else the channels.
func (m model) opening() model {
	switch {
	case firstRun(m.env):
		return m.newProfile(true)
	case m.env.Profile.Err != nil:
		m.view, m.ids = viewIdentities, groupRows(identityRows(m.env, m.env))
		m.flash = "the profile " + profileName(m.env.Profile) + " cannot be used here: the Sign-in box says why and what to do"
	case !HasProfile(m.env):
		m.view, m.ids = viewIdentities, groupRows(identityRows(m.env, m.env))
		m.flash = "no profile is chosen here: enter opens one, u uses it for this machine"
	case plugin.UsesOIDC(m.env) && plugin.Username(m.env) == "":
		m.view, m.ids = viewIdentities, groupRows(identityRows(m.env, m.env))
		m.flash = "you are not signed in: press l to sign in"
	}

	return m
}

// Run starts the TUI, acting as env. acct is what the Sign-in box of the ACCOUNTS tab runs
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
	m := model{env: env, who: who, view: viewList, theme: theme, md: widget.NewMarkdown(theme), acct: acct, setup: setup, help1: setup.Help, galactic: galacticOn()}
	p := tea.NewProgram(m.opening(), tea.WithAltScreen())
	_, err := p.Run()
	return err
}

// toggleGate turns the gate at i on or off. With a list of contexts, it asks
// first and then turns the gate fully on: the list goes away.
func (m model) toggleGate(i int) model {
	_, states := plugin.ReadGates(m.env)
	if i >= len(states) {
		return m
	}

	listed := states[i].State == plugin.GateContexts
	ask := "space again turns it fully on, and removes " + strings.Join(states[i].Contexts, ", ") + " from the list"
	if listed && m.flash != ask {
		m.flash = ask
		return m
	}

	if err := plugin.SetGate(states[i].Name, listed || states[i].State == plugin.GateOff); err != nil {
		m.flash = err.Error()
		return m
	}

	_, states = plugin.ReadGates(m.env)
	m.flash = "the " + states[i].Name + " gate is " + states[i].Word()
	if states[i].Source != plugin.GatesPath() {
		m.flash += "; " + states[i].Source + " decides, because the stricter answer wins"
	}

	return m
}
