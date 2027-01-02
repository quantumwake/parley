package tui

// settings.go — the SETTINGS tab: the name, the features and the gates.
//
// Problem: the guide of the row under the cursor was drawn in the middle of the
// list. Each guide has its own length, so each key moved the rows below it. In a
// small window the top of the list, with the cursor, was not on the screen.
//
// Decision: two boxes, the list and the guide below it. Their sizes come from
// the size of the window only, never from the cursor. The row under the cursor
// is lit over its whole width. A guide that does not fit says so, and enter
// shows all of it.

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/plugin"
)

// setting is one line of the list. A part title has at = -1: the cursor does
// not stop there.
type setting struct {
	at                int
	name, state, from string
	what              string
	guide             []string
}

// minGuide is the fewest lines of a guide that are worth a box.
const minGuide = 3

// settingLines is the list: the name, then each feature, then each gate. dir is
// the directory whose project file counts (.parley-features); "" reads none. w
// is the room for the text of a guide.
func settingLines(env plugin.Env, dir string, w int) []setting {
	handle := plugin.Participant(env)
	if handle == "" {
		handle = "(unnamed: others see this machine's identity)"
	}

	out := []setting{{name: "name", what: handle, guide: wrapWords("The name that this session posts under. Press e to change it.", w)}}
	out = append(out, setting{at: -1, name: "FEATURES", what: "optional parts of parley"})
	for i, f := range plugin.Features {
		st := plugin.FeatureAt(env, dir, f.Name)
		out = append(out, setting{at: i + 1, name: f.Name, state: onOff(st.On), from: sourceWord(st.Source), what: f.What, guide: featureGuide(f, st, w)})
	}

	out = append(out, setting{at: -1, name: "GATES", what: "a check before each shell command of an agent"})
	_, states := plugin.ReadGates(env)
	for i, s := range states {
		state := "ON"
		if s.State == plugin.GateOff {
			state = "off"
		}

		out = append(out, setting{at: len(plugin.Features) + 1 + i, name: s.Name, state: state, what: s.What, guide: gateGuide(s, w)})
	}

	return out
}

// draw is the line, w columns wide. The one under the cursor is lit as a whole.
func (s setting) draw(selected bool, w int) string {
	if s.at < 0 {
		return bright.Render(s.name) + dim.Render("  "+s.what)
	}

	if selected {
		text := fmt.Sprintf("▶ %-14s %-3s  %-8s %s", s.name, s.state, s.from, s.what)
		return invert.Render(cellPlain(xansi.Truncate(text, w, "…"), w))
	}

	style := dim
	if s.state == "ON" {
		style = green
	}

	return fmt.Sprintf("  %-14s %s  %s", s.name, cell(style, s.state, 3), dim.Render(fmt.Sprintf("%-8s %s", s.from, s.what)))
}

// settingsSizes is how many lines of the list and of the guide show, for a list
// of n lines and a longest guide of g, in a window height rows high. It does
// not know the cursor, so no key changes it. guide 0 is no guide box.
func settingsSizes(n, g, height int) (list, guide int) {
	if height <= 0 {
		return n, g
	}

	room := height - 6 // the title and its rule, the status line and its rule, the edges of the list
	list = min(n, room-2-minGuide)
	if list < 3 {
		return max(1, min(n, room)), 0
	}

	return list, min(g, room-2-list)
}

// scrolled is the first line to show, so that line at is among the rows lines
// that show. It moves only when at would not be there. The title over the first
// line of a part comes with it.
func scrolled(lines []setting, top, at, rows int) int {
	first := at
	if at > 0 && lines[at-1].at < 0 && rows > 1 {
		first--
	}

	top = max(min(top, first), at-rows+1)
	return max(0, min(top, len(lines)-rows))
}

// settingsScreen is the two boxes, or the whole guide after enter.
func (m model) settingsScreen(dir string, width int) string {
	inner := boxInner(width)
	lines := settingLines(m.env, dir, inner)
	at, longest := 0, 0
	for i, s := range lines {
		if s.at == m.cursor {
			at = i
		}

		longest = max(longest, len(s.guide))
	}

	if m.editing {
		lines[0].what = m.handle + "█"
	}

	sel := lines[at]
	title := strings.TrimSpace(sel.name + "  " + sel.state)
	if m.guideOpen {
		rows := len(sel.guide)
		if m.height > 0 {
			rows = max(1, min(rows, m.height-6))
		}

		top := max(0, min(m.guideTop, len(sel.guide)-rows))
		return box(title, more(top, len(sel.guide)-top-rows)+"esc goes back", strings.Join(sel.guide[top:top+rows], "\n"), width)
	}

	rows, room := settingsSizes(len(lines), longest, m.height)
	top := scrolled(lines, m.top, at, rows)
	var list []string
	for i, s := range lines[top : top+rows] {
		list = append(list, s.draw(top+i == at, inner))
	}

	out := box("Settings", more(top, len(lines)-top-rows)+"space: on or off", strings.Join(list, "\n"), width)
	if room == 0 {
		return out
	}

	text, hint := sel.guide, ""
	if len(text) > room {
		text, hint = text[:room], "enter shows all"
	}

	// The box keeps its size when this guide is a short one.
	return out + "\n" + box(title, hint, strings.Join(text, "\n")+strings.Repeat("\n ", room-len(text)), width)
}

// more says how many lines are above and below the ones that show.
func more(above, below int) string {
	s := ""
	if above > 0 {
		s += fmt.Sprintf("↑ %d more · ", above)
	}

	if below > 0 {
		s += fmt.Sprintf("↓ %d more · ", below)
	}

	return s
}

// settingsMoved is the screen after the cursor moved: the list goes along only
// when the cursor would leave it, and what the last key did is not said about
// another line.
func (m model) settingsMoved() model {
	m.flash = ""
	w := m.width
	if w <= 0 {
		w = 92
	}

	lines := settingLines(m.env, workDir(), boxInner(w))
	at, longest := 0, 0
	for i, s := range lines {
		if s.at == m.cursor {
			at = i
		}

		longest = max(longest, len(s.guide))
	}

	rows, _ := settingsSizes(len(lines), longest, m.height)
	m.top = scrolled(lines, m.top, at, rows)
	return m
}

// guideKey is a key while the whole guide shows. false leaves it to the others.
func (m model) guideKey(msg tea.KeyMsg) (model, bool) {
	switch msg.String() {
	case "esc", "enter", "q":
		m.guideOpen = false
	case "up", "k":
		m.guideTop = max(0, m.guideTop-1)
	case "down", "j":
		w := m.width
		if w <= 0 {
			w = 92
		}

		for _, s := range settingLines(m.env, workDir(), boxInner(w)) {
			if s.at == m.cursor && m.height > 0 {
				m.guideTop = max(0, min(m.guideTop+1, len(s.guide)-max(1, m.height-6)))
			}
		}
	default:
		return m, false
	}

	return m, true
}

// wrapped is each of texts in lines of at most w columns, drawn in style.
func wrapped(style lipgloss.Style, w int, texts ...string) []string {
	var out []string
	for _, t := range texts {
		for _, l := range wrapWords(t, w) {
			out = append(out, style.Render(l))
		}
	}

	return out
}

// gateGuide is the guide of a gate.
func gateGuide(s plugin.CommandGateState, w int) []string {
	out := wrapped(lipgloss.NewStyle(), w, "This gate is "+s.Word()+". It checks "+s.What+".")
	out = append(out, wrapped(dim, w, "Set by: "+s.Source, "It counts from the next command of an agent. No restart is needed.")...)
	if s.Name == gate.KubernetesGate {
		out = append(out, wrapped(dim, w, "To allow one cluster only, in a terminal: parley gates allow kubernetes --context <name>")...)
	}

	return out
}

// featureGuide is the guide of the feature f: what it does first, because a
// small window shows only the first lines.
func featureGuide(f plugin.Feature, st plugin.FeatureState, w int) []string {
	g := plugin.FeatureGuides[f.Name]
	def, where := "off", "this machine only"
	if f.Default {
		def = "on"
	}

	if f.Project {
		where = "this machine, or a project"
	}

	out := wrapped(lipgloss.NewStyle(), w, g.About...)
	out = append(out, wrapped(dim, w, fmt.Sprintf("Set by %s. Default: %s. For %s.", sourceWord(st.Source), def, where))...)
	if g.Diagram != "" {
		out = append(out, "")
		for _, l := range strings.Split(g.Diagram, "\n") {
			out = append(out, "  "+amber.Render(l))
		}

		out = append(out, "")
	}

	if st.Path != "" {
		out = append(out, wrapped(dim, w, "Set in "+st.Path+".")...)
	}

	page := "docs/guides/04_features.md"
	if g.Docs != "" && g.Docs != page {
		page += " and " + g.Docs
	}

	return append(out, wrapped(dim, w, g.After, "More, in the parley repository: "+page)...)
}

// sourceWord is the switch that decided, in one short word.
func sourceWord(s plugin.FeatureSource) string {
	if s == plugin.FromEnv {
		return "env"
	}

	return string(s)
}
