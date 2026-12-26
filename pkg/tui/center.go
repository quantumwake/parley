package tui

// center.go — the command center: knobs, not a window.
//
// Problem: the TUI was only a viewer. Decision: it is a control center
// for this machine: the sessions here, what each follows, and the
// controls, in a retro terminal style.
//
// So there is a SESSIONS tab — who is on this machine, what each speaks
// under, what each is doing — and a SETTINGS tab, where the knobs actually
// turn: the name, the optional paths, the listener (frame.go has the tabs). The stream
// stays one keypress away for context and is not where the work happens.
//
// Everything drawn here is read from disk, so a keypress never waits on
// the network. What is NOT knowable locally — other people's readers and
// writers across the tenant — is absent rather than faked; it lives in
// statefs.ai's presence surface, not in parley's state.

import (
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/plugin"
)

// The phosphor palette: amber for what is live, green for what is ready,
// dim for what is off. Colour says state, never decoration.
var (
	amber  = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	green  = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	dim    = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	bright = lipgloss.NewStyle().Foreground(lipgloss.Color("231")).Bold(true)
	rule   = lipgloss.NewStyle().Foreground(lipgloss.Color("238"))
	invert = lipgloss.NewStyle().Foreground(lipgloss.Color("16")).Background(lipgloss.Color("214")).Bold(true)
)

// stateDot is the one-glyph reading of what a seat is doing.
func stateDot(s plugin.Seat) string {
	switch {
	case s.Unreachable:
		return dim.Render("○")
	case s.State == "working", s.State == "thinking":
		return amber.Render("●")
	case s.Listening:
		return green.Render("●")
	case s.State == "listening":
		return dim.Render("◐")
	}

	return dim.Render("·")
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "—"
	}

	d := time.Since(t).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}

	return fmt.Sprintf("%dh", int(d.Hours()))
}

// cell pads to a width and THEN styles it: styling first counts the
// escape codes as characters and every column downstream goes ragged.
// The padding counts columns rather than bytes, because a dash or a dot
// in a status is one column and three bytes.
func cell(style lipgloss.Style, text string, w int) string {
	return style.Render(cellPlain(text, w))
}

// cellPlain is cell without the styling, for a header row.
func cellPlain(text string, w int) string {
	r := []rune(text)
	for lipgloss.Width(string(r)) > w {
		r = r[:len(r)-1]
	}

	return string(r) + strings.Repeat(" ", w-lipgloss.Width(string(r)))
}

// LiveFor is how recently a seat must have done something to be shown by
// name. This laptop has fifty-odd session directories, nearly all of them
// finished days ago; a board of corpses hides the seats that are actually
// working.
const LiveFor = 6 * time.Hour

// live splits the seats into those worth a row and a count of the rest.
func live(seats []plugin.Seat) (shown []plugin.Seat, idle int) {
	for _, s := range seats {
		last := s.StateAt
		if s.ArmedAt.After(last) {
			last = s.ArmedAt
		}

		if s.Closed && !s.Listening {
			idle++
			continue
		}

		if s.Me || s.Listening || (!last.IsZero() && time.Since(last) < LiveFor) {
			shown = append(shown, s)
			continue
		}

		idle++
	}

	return shown, idle
}

// seatsPanel draws who is on this machine.
func seatsPanel(seats []plugin.Seat, cursor int, width int) string {
	shown, _ := live(seats)

	var b strings.Builder
	b.WriteString(dim.Render("    "+cellPlain("NAME", 14)+cellPlain("STATE", 11)+cellPlain("LISTENER", 12)+cellPlain("FOLLOWS", 8)+cellPlain("BEHIND", 8)+"SESSION") + "\n")

	for i, s := range shown {
		handle, style := s.Handle, bright
		switch {
		case handle == "":
			handle, style = "(unnamed)", dim
		case s.Me:
			style = amber
		}

		listener, lstyle := "—", dim
		switch {
		case s.Listening:
			listener, lstyle = "armed "+ago(s.ArmedAt), green
		case !s.ArmedAt.IsZero():
			listener = "gone"
		}

		behind, bstyle := "·", dim
		if s.Behind > 0 {
			behind, bstyle = fmt.Sprint(s.Behind), amber
		}

		state := s.State
		if state == "" {
			state = "—"
		}

		marker := "  "
		if i == cursor {
			marker = invert.Render("▶ ")
		}

		b.WriteString(marker + stateDot(s) + " " +
			cell(style, handle, 14) +
			cell(dim, state, 11) +
			cell(lstyle, listener, 12) +
			cell(dim, fmt.Sprint(s.Follows), 8) +
			cell(bstyle, behind, 8) +
			dim.Render(seatLabel(s)) + "\n")
	}

	return b.String()
}

// seatsHint is the count of the Sessions box: here, and idle not shown.
func seatsHint(seats []plugin.Seat) string {
	shown, idle := live(seats)
	hint := fmt.Sprintf("%d here", len(shown))
	if idle > 0 {
		hint += fmt.Sprintf(" · %d idle, not shown", idle)
	}

	return hint
}

// controlsPanel is where the knobs are, and it says what each one does
// rather than assuming the reader remembers. dir is the directory whose
// project file counts (.parley-features); "" reads none.
//
// Each feature says which switch decided it. The feature under the cursor
// also gets its guide: what it does, a small diagram, and the page with
// the full text (plugin.FeatureGuides).
func controlsPanel(env plugin.Env, dir string, cursor int, width int) string {
	var b strings.Builder
	handle := plugin.Participant(env)
	shown := amber.Render(handle)
	if handle == "" {
		shown = dim.Render("(unnamed — others see this machine's identity)")
	}

	b.WriteString(fmt.Sprintf("  %s %-16s %s\n", pointer(cursor, 0), "name", shown))
	b.WriteString(dim.Render("     what this session posts under; e to change") + "\n\n")

	for i, f := range plugin.Features {
		st := plugin.FeatureAt(env, dir, f.Name)
		state := dim.Render("off")
		if st.On {
			state = green.Render("ON ")
		}

		b.WriteString(fmt.Sprintf("  %s %-16s %s  %s  %s\n", pointer(cursor, i+1), f.Name, state, dim.Render(fmt.Sprintf("%-7s", sourceWord(st.Source))), dim.Render(f.What)))
	}

	if cursor > 0 && cursor <= len(plugin.Features) {
		f := plugin.Features[cursor-1]
		b.WriteString("\n" + featureGuide(f, plugin.FeatureAt(env, dir, f.Name), width))
	}

	b.WriteString(gatesPanel(env, cursor-1-len(plugin.Features), width))
	b.WriteString("\n" + keyLine([2]string{"space", "this machine"}, [2]string{"p", "this project (where allowed)"}, [2]string{"e", "edit the name"}) + "\n")
	return b.String()
}

// gatesPanel is the part GATES of the settings: which commands of an agent are
// checked before they run. cursor is the gate under it.
func gatesPanel(env plugin.Env, cursor, width int) string {
	var b strings.Builder
	_, states := plugin.ReadGates(env)
	b.WriteString("\n  " + bright.Render("GATES") + dim.Render("  a check before each shell command of an agent") + "\n")
	for i, s := range states {
		state := green.Render("ON ")
		if s.State == plugin.GateOff {
			state = dim.Render("off")
		}

		b.WriteString(fmt.Sprintf("  %s %-16s %s  %s\n", pointer(cursor, i), s.Name, state, dim.Render(s.What)))
	}

	if cursor < 0 || cursor >= len(states) {
		return b.String()
	}

	s := states[cursor]
	w := max(30, min(width, 92)) - 4
	b.WriteString("\n  " + bright.Render(s.Name+"  "+s.Word()) + "\n  " + rule.Render(strings.Repeat("─", w)) + "\n")
	lines := []string{s.What + ".", "Set by: " + s.Source, "It counts from the next command of an agent. No restart is needed."}
	if s.Name == gate.KubernetesGate {
		lines = append(lines, "To allow one cluster only, in a terminal: parley gates allow kubernetes --context <name>")
	}

	for _, line := range lines {
		for _, l := range wrapWords(line, w) {
			b.WriteString("  " + l + "\n")
		}
	}

	return b.String()
}

// sourceWord is the switch that decided, in one short word.
func sourceWord(s plugin.FeatureSource) string {
	if s == plugin.FromEnv {
		return "env"
	}

	return string(s)
}

// featureGuide is the box under the list for the feature f.
func featureGuide(f plugin.Feature, st plugin.FeatureState, width int) string {
	g := plugin.FeatureGuides[f.Name]
	w := max(30, min(width, 92)) - 4

	var b strings.Builder
	def := "default off"
	if f.Default {
		def = "default on"
	}

	where := "this machine only"
	if f.Project {
		where = "this machine or a project"
	}

	head := fmt.Sprintf("%s  %s · set by %s · %s · %s", f.Name, onOff(st.On), sourceWord(st.Source), def, where)
	b.WriteString("  " + bright.Render(head) + "\n")
	b.WriteString("  " + rule.Render(strings.Repeat("─", w)) + "\n")
	for _, line := range g.About {
		for _, l := range wrapWords(line, w) {
			b.WriteString("  " + l + "\n")
		}
	}

	if g.Diagram != "" {
		b.WriteString("\n")
		for _, l := range strings.Split(g.Diagram, "\n") {
			b.WriteString("    " + amber.Render(l) + "\n")
		}
	}

	b.WriteString("\n")
	if st.Path != "" {
		b.WriteString(dim.Render("  Set in "+st.Path+".") + "\n")
	}

	if g.After != "" {
		b.WriteString(dim.Render("  "+g.After) + "\n")
	}

	more := "docs/guides/04_features.md"
	if g.Docs != "" && g.Docs != more {
		more += " and " + g.Docs
	}

	b.WriteString(dim.Render("  More, in the parley repository: "+more) + "\n")

	return b.String()
}

// wrapWords breaks s into lines of at most w columns, at spaces.
func wrapWords(s string, w int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(s) {
		switch {
		case line == "":
			line = word
		case len(line)+1+len(word) > w:
			lines, line = append(lines, line), word
		default:
			line += " " + word
		}
	}

	if line != "" {
		lines = append(lines, line)
	}

	return lines
}

func pointer(cursor, at int) string {
	if cursor == at {
		return invert.Render("▶")
	}

	return " "
}

// seatLabel is the seat's name from the plugin (an agent's short id, a
// terminal tab's tty:ttys003, a script's proc:4242), or its short id from
// a plugin that names none.
func seatLabel(s plugin.Seat) string {
	if s.Name != "" {
		return s.Name
	}

	return short(s.Session)
}

func short(session string) string {
	if len(session) > 8 {
		return session[:8]
	}

	return session
}

func max(a, b int) int {
	if a > b {
		return a
	}

	return b
}

func min(a, b int) int {
	if a < b {
		return a
	}

	return b
}

// handleKey types a handle. It is the one editable field, because it is
// the one knob whose value is not a yes or a no.
func (m model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.editing, m.handle = false, ""
		return m, nil
	case tea.KeyEnter:
		m.editing = false
		name := strings.TrimSpace(m.handle)
		if name == "" {
			m.flash = "a handle is required"
			return m, nil
		}

		updated, err := plugin.SetParticipant(m.env, name)
		if err != nil {
			m.flash = err.Error()
			return m, nil
		}

		m.flash = fmt.Sprintf("speaking as %s; %d conversation(s) updated, later joins inherit it", name, updated)
		m.seats = plugin.Seats(m.env)
		return m, nil
	case tea.KeyBackspace:
		if m.handle != "" {
			m.handle = m.handle[:len(m.handle)-1]
		}
	case tea.KeyRunes:
		m.handle += string(msg.Runes)
	}

	return m, nil
}

// rowCount is how far the cursor may travel on the screen in front of it.
func (m model) rowCount() int {
	switch m.view {
	case viewSeats:
		return len(m.seats)
	case viewControls:
		return len(plugin.Features) + 1 + len(plugin.CommandGates) // the handle, each feature, each gate
	case viewIdentities:
		if m.as.orgsOpen {
			return len(m.as.orgs)
		}

		return len(m.ids)
	}

	return len(m.visible())
}

func onOff(on bool) string {
	if on {
		return "ON"
	}

	return "off"
}

// workDir is the directory whose project file counts: where the TUI runs.
func workDir() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}

	return dir
}
