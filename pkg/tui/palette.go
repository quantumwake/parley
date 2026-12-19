package tui

// palette.go is the command search: ":" opens it on every screen. A person
// types part of a command or of what it does, tab completes, enter runs it,
// and its answer shows here (run.go).
//
// The commands come from internal/catalog, the flags from each command's
// help, and the names (channels, profiles, keys, features) from what the TUI
// already has. Completing never asks the network.

import (
	"regexp"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/internal/catalog"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// palette is the open command search.
type palette struct {
	input   textinput.Model
	cursor  int      // the suggestion chosen with the arrows; -1 is none
	asking  []string // a command that waits for a "y"
	running string   // the command that runs now
	said    *ranMsg  // the last command's answer, while it shows
	top     int      // the first line of the answer in view
	note    string   // why enter did nothing
}

// suggestion is one line under the input: what tab puts in, and what it is.
type suggestion struct {
	fill string
	args string
	note string
}

const paletteID = "palette"

func (m model) openPalette() (tea.Model, tea.Cmd) {
	in := textinput.New()
	in.Prompt = ": "
	in.Placeholder = "type a command, or what you want to do"
	in.Focus()
	m.pal, m.flash, m.err = &palette{input: in, cursor: -1}, "", ""
	return m, textinput.Blink
}

// paletteKey is a key while the search is open.
func (m model) paletteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	p := *m.pal
	m.pal = &p
	if msg.Type == tea.KeyCtrlC {
		return m, tea.Quit
	}

	if msg.Type == tea.KeyCtrlG {
		return m.toggleGalactic(), nil
	}

	switch {
	case p.asking != nil:
		args := p.asking
		p.asking = nil
		if msg.String() != "y" {
			p.note = "nothing was run"
			m.pal = &p
			return m, nil
		}

		return m.start(p, args)
	case p.running != "":
		return m, nil
	case p.said != nil:
		return m.answerKey(p, msg)
	}

	shown := m.suggest(p.input.Value())
	switch msg.Type {
	case tea.KeyEsc:
		m.pal = nil
		return m, nil
	case tea.KeyUp, tea.KeyCtrlP:
		p.cursor = max(m.marked(p, shown)-1, -1)
	case tea.KeyDown, tea.KeyCtrlN:
		p.cursor = min(m.marked(p, shown)+1, len(shown)-1)
	case tea.KeyTab:
		p = p.fill(shown)
	case tea.KeyEnter:
		return m.paletteEnter(p, shown)
	default:
		var cmd tea.Cmd
		p.input, cmd = p.input.Update(msg)
		p.cursor, p.note = -1, ""
		m.pal = &p
		return m, cmd
	}

	m.pal = &p
	return m, nil
}

// answerKey scrolls a command's answer, or goes back to the search.
func (m model) answerKey(p palette, msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	last := max(len(m.answerLines(p))-m.answerRoom(), 0)
	switch msg.String() {
	case "up", "k":
		p.top = max(p.top-1, 0)
	case "down", "j":
		p.top = min(p.top+1, last)
	case "pgup", "b":
		p.top = max(p.top-m.answerRoom(), 0)
	case "pgdown", " ", "f":
		p.top = min(p.top+m.answerRoom(), last)
	case "g", "home":
		p.top = 0
	case "G", "end":
		p.top = last
	case "esc", "q", "enter":
		p.said, p.top = nil, 0
		p.input.SetValue("")
	}

	m.pal = &p
	return m, nil
}

// marked is the suggestion that carries the mark, -1 for none. The mark and
// the enter key agree: with a mark, enter takes that suggestion; with a whole
// command on the line and nothing chosen, there is no mark and enter runs
// the line. The one exception is the command itself, marked as it is typed:
// there the mark and the line are the same.
func (m model) marked(p palette, shown []suggestion) int {
	if len(shown) == 0 || p.cursor >= 0 {
		return min(p.cursor, len(shown)-1)
	}

	words, _ := splitLine(p.input.Value())
	c, rest, ok := catalog.Find(afterParley(words))
	if !ok || (len(rest) == 0 && shown[0].fill == c.Name) {
		return 0
	}

	return -1
}

// enterTakes is true when enter puts the marked suggestion on the line, and
// false when it runs the line.
func (m model) enterTakes(p palette, shown []suggestion) bool {
	words, _ := splitLine(p.input.Value())
	_, _, ok := catalog.Find(afterParley(words))
	return len(shown) > 0 && (!ok || p.cursor >= 0)
}

// fill puts the marked suggestion in the input, or the first one.
func (p palette) fill(shown []suggestion) palette {
	if len(shown) == 0 {
		return p
	}

	p.input.SetValue(shown[max(min(p.cursor, len(shown)-1), 0)].fill + " ")
	p.input.CursorEnd()
	p.cursor, p.note = -1, ""
	return p
}

// paletteEnter runs a whole command, and completes one that is not.
func (m model) paletteEnter(p palette, shown []suggestion) (tea.Model, tea.Cmd) {
	words, err := splitLine(p.input.Value())
	if err != nil {
		p.note = err.Error()
		m.pal = &p
		return m, nil
	}

	words = afterParley(words)
	c, rest, ok := catalog.Find(words)
	// Only a command that is on the line runs. Enter on a suggestion puts it
	// there, and the next enter runs it.
	if m.enterTakes(p, shown) {
		p = p.fill(shown)
		p.note = "enter again runs it"
		m.pal = &p
		return m, nil
	}

	switch {
	case !ok:
		p.note = "there is no such command"
	case slices.ContainsFunc(rest, namesProfile):
		p.note = "commands here act as " + m.env.Profile.Label() + "; for another profile, open it on the PROFILES screen"
	case c.Name == "enroll":
		return m.enrollHere(p, rest)
	case c.Outside:
		p.note = "run this one in a terminal: parley " + c.Name
	case given(rest) < c.Needs():
		p.note = "it needs " + c.Args
	case c.Asks(rest):
		p.asking = words
	default:
		return m.start(p, words)
	}

	m.pal = &p
	return m, nil
}

// enrollHere asks for the enrollment URL where it does not show. A URL on
// the search line is on the screen, and would be an argument of the command.
func (m model) enrollHere(p palette, rest []string) (tea.Model, tea.Cmd) {
	switch {
	case slices.ContainsFunc(rest, func(w string) bool { return strings.HasPrefix(w, "-") }):
		p.note = "with flags, run this one in a terminal: parley enroll"
	case !HasProfile(m.env) && !m.env.Profile.Named():
		p.note = "make a profile first: n on the PROFILES screen"
	case plugin.UsesOIDC(m.env):
		p.note = "this profile signs in with a login, not with a key: run login"
	default:
		m.pal = nil
		return m.signInTo(hereRows(m.env, m.env)[0])
	}

	m.pal = &p
	return m, nil
}

// namesProfile is true for a --profile flag in any spelling that parley
// takes. It would win over the profile on the screen.
func namesProfile(w string) bool {
	name, _, _ := strings.Cut(w, "=")
	return name == "--profile" || name == "-profile"
}

// given is how many words of rest are not flags.
func given(rest []string) int {
	n := 0
	for _, w := range rest {
		if !strings.HasPrefix(w, "-") {
			n++
		}
	}

	return n
}

func afterParley(words []string) []string {
	if len(words) > 0 && words[0] == "parley" {
		return words[1:]
	}

	return words
}

func (m model) start(p palette, words []string) (tea.Model, tea.Cmd) {
	c, _, _ := catalog.Find(words)
	p.running, p.note = asTyped(words), ""
	m.pal = &p
	return m, m.runner()(paletteID, m.asProfile(words), nil, c.Terminal)
}

// asTyped is a command as a person would type it: a name with a space or a
// quote in it shows as the one word it is.
func asTyped(words []string) string {
	out := []string{"parley"}
	for _, w := range words {
		out = append(out, quoted(w))
	}

	return strings.Join(out, " ")
}

// paletteRan shows a command's answer. What it changed (a profile, a
// channel) is read again.
func (m model) paletteRan(msg ranMsg) (tea.Model, tea.Cmd) {
	m = m.reloaded()
	m.ids = identityRows(m.env, m.channelEnv())
	if m.pal != nil {
		p := *m.pal
		p.running, p.said, p.top = "", &msg, 0
		m.pal = &p
	}

	return m, loadList(m.channelEnv())
}

var flagWord = regexp.MustCompile(`--[a-z][a-z-]*`)

// suggest is what fits the typed line: commands, then the names and flags
// that can follow the command.
func (m model) suggest(line string) []suggestion {
	all, start, _ := cutLine(line)
	words := afterParley(all)
	between := start == len(line) // the line ends after a space
	c, rest, ok := catalog.Find(words)
	if !ok || (len(rest) == 0 && !between) {
		return m.suggestCommands(strings.Join(words, " "))
	}

	// What stands before the word being typed stays as it was typed.
	word, base := "", line[:start]
	if !between {
		word, rest = rest[len(rest)-1], rest[:len(rest)-1]
	}

	var out []suggestion
	add := func(v, note string) {
		if strings.HasPrefix(strings.ToLower(v), strings.ToLower(word)) && v != word {
			out = append(out, suggestion{fill: base + quoted(v), note: note})
		}
	}

	if given(rest) == 0 {
		for _, n := range m.names(c.Args) {
			add(n[0], n[1])
		}
	}

	if m.help1 != nil {
		seen := map[string]bool{}
		for _, f := range flagWord.FindAllString(m.help1(c.Name), -1) {
			if !seen[f] && !slices.Contains(rest, f) {
				seen[f] = true
				add(f, "")
			}
		}
	}

	return out
}

// suggestCommands leaves the advanced ones out of an empty search, unless
// Galactic mode is on. A search finds all of them.
func (m model) suggestCommands(typed string) []suggestion {
	var out []suggestion
	for _, c := range catalog.Search(typed) {
		if c.Outside || (typed == "" && c.Advanced && !m.galactic) {
			continue
		}

		out = append(out, suggestion{fill: c.Name, args: c.Args, note: c.Short})
	}

	return out
}

// names is what can stand for a command's first argument, with a note.
func (m model) names(args string) [][2]string {
	var out [][2]string
	switch {
	case strings.Contains(args, "channel"):
		for _, r := range m.rows {
			if strings.HasPrefix(r.Name, "-") {
				continue // a command would read it as a flag
			}

			out = append(out, [2]string{r.Name, r.Description})
		}
	case strings.Contains(args, "profile"):
		for _, n := range profile.List() {
			out = append(out, [2]string{n, ""})
		}
	case strings.Contains(args, "identity"):
		if !plugin.UsesOIDC(m.env) {
			for _, id := range plugin.Identities(m.env.IdentityPath) {
				out = append(out, [2]string{id.Name, id.Username})
			}
		}
	case strings.Contains(args, "feature"):
		for _, f := range plugin.Features {
			out = append(out, [2]string{f.Name, ""})
		}
	case strings.Contains(args, "|"):
		for _, v := range strings.Split(strings.Trim(args, "<>[]"), "|") {
			out = append(out, [2]string{v, ""})
		}
	}

	return out
}

// paletteView draws the search, or the answer of the last command.
func (m model) paletteView(width int) string {
	p := *m.pal
	if p.said != nil {
		return m.answerView(p, width)
	}

	var b strings.Builder
	b.WriteString(bright.Render("COMMANDS") + dim.Render("  search, complete with tab, run with enter") + "\n\n")
	b.WriteString("  " + p.input.View() + "\n\n")
	switch {
	case p.asking != nil:
		b.WriteString(amber.Render("  Run "+asTyped(p.asking)+" ?") + "  y runs it, any other key does not\n")
		return b.String()
	case p.running != "":
		b.WriteString(amber.Render("  "+p.running) + dim.Render("  is running…") + "\n")
		return b.String()
	case p.note != "":
		b.WriteString(amber.Render("  "+p.note) + "\n\n")
	}

	shown := m.suggest(p.input.Value())
	mark := m.marked(p, shown)
	detail := m.commandDetail(p, shown, mark, width)
	room := max(m.room()-6-len(detail), 4)
	from := max(min(mark-room/2, len(shown)-room), 0)
	for i := from; i < min(from+room, len(shown)); i++ {
		s, sign, style := shown[i], "  ", amber
		if i == mark {
			sign, style = invert.Render("▶")+" ", bright
		}

		name := s.fill
		if s.args != "" {
			name += " " + s.args
		}

		b.WriteString(xansi.Truncate("  "+sign+cell(style, name, 34)+" "+dim.Render(oneLine(clean(s.note))), width, "…") + "\n")
	}

	if len(shown) == 0 && p.input.Value() != "" {
		b.WriteString(dim.Render("  enter runs it as it is") + "\n")
	}

	for _, l := range detail {
		b.WriteString(l + "\n")
	}

	return b.String()
}

// commandDetail is, in Galactic mode, the help of the marked command, or of
// the one on the line.
func (m model) commandDetail(p palette, shown []suggestion, mark, width int) []string {
	if !m.galactic || m.help1 == nil {
		return nil
	}

	line := p.input.Value()
	if mark >= 0 {
		line = shown[mark].fill
	}

	words, _ := splitLine(line)
	c, _, ok := catalog.Find(afterParley(words))
	if !ok {
		return nil
	}

	lines := strings.Split(strings.TrimRight(m.help1(c.Name), "\n"), "\n")
	most := max(m.room()/3, 3)
	if len(lines) > most {
		lines = append(lines[:most-1], "  … parley help "+c.Name)
	}

	out := []string{"", rule.Render(strings.Repeat("─", max(20, min(width, 110))))}
	for _, l := range lines {
		out = append(out, dim.Render(xansi.Truncate(l, width, "…")))
	}

	return out
}

func (m model) answerLines(p palette) []string {
	out := strings.TrimRight(p.said.out, "\n")
	if out == "" && p.said.err == nil {
		out = "done"
	}

	if out == "" {
		return nil
	}

	return strings.Split(xansi.Hardwrap(out, max(m.width-4, 20), true), "\n")
}

func (m model) answerRoom() int { return max(m.room()-4, 3) }

// room is how many lines a screen has between the title and the status bar.
func (m model) room() int {
	if m.height <= 0 {
		return 24
	}

	return max(m.height-5, 8)
}

func (m model) answerView(p palette, width int) string {
	var b strings.Builder
	b.WriteString(bright.Render(asTyped(p.said.args)) + "\n\n")
	lines := m.answerLines(p)
	for _, l := range lines[min(p.top, len(lines)):min(p.top+m.answerRoom(), len(lines))] {
		b.WriteString("  " + l + "\n")
	}

	if p.said.err != nil {
		b.WriteString("\n" + amber.Render(xansi.Truncate("  it did not work: "+p.said.err.Error(), width, "…")) + "\n")
	}

	return b.String()
}

// paletteStatus is the keys of the moment.
func (m model) paletteStatus() string {
	switch p := *m.pal; {
	case p.said != nil:
		return " j/k scroll · enter or esc: another command"
	case p.asking != nil:
		return " y runs it · any other key does not"
	case p.running != "":
		return " running…"
	}

	enter := "enter runs the line"
	if m.enterTakes(*m.pal, m.suggest(m.pal.input.Value())) {
		enter = "tab or enter takes the marked one"
	}

	return " type to search · ↑/↓ choose · " + enter + " · ctrl+g Galactic mode · esc closes"
}
