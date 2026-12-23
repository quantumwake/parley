package tui

// choose.go — one question, answered with the arrow keys: the guides of
// `parley login`, `parley setup` and `parley accounts guide` on a terminal
// (cmd/parley/guide.go, seatguide.go).
//
// Problem: the guides printed numbered answers and asked "Choose 1-3:". A
// person had to match numbers to labels, the default was a word in brackets,
// and nothing said what a choice would do.
//
// Decision: on a terminal, each question is a small program of its own: ↑/↓
// (or j/k) move, enter chooses, esc or q goes back; the default is chosen
// before the first key, and a faint line under each choice says what it does.
// A header says where the person is (This machine › statefs-io › who acts).
// It draws in place, not on a screen of its own, and leaves one line with the
// answer, so the terminal keeps the whole guide with what the guide printed
// between the questions. The numbered text stays for pipes, tests and
// --no-tui: the caller decides, this file only draws.

import (
	"errors"
	"io"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"
)

// Choice is one answer.
type Choice struct {
	Label  string
	Hint   string // one faint line under the label: what the choice does
	Closed string // why it cannot be chosen; "" when it can
}

// Question is one question of a guide.
type Question struct {
	Header  string // where the person is, such as This machine › statefs-io › who acts
	Title   string
	Note    string // a faint line under the title
	Choices []Choice
	Default int // the choice that is chosen before the first key
}

// ErrBack is esc, q or ctrl+c: the person goes back, or stops.
var ErrBack = errors.New("back")

// chooser is the model of one question. chosen is -1 until enter.
type chooser struct {
	q      Question
	cursor int
	chosen int
	back   bool
	width  int
}

func newChooser(q Question) chooser {
	c := chooser{q: q, chosen: -1, cursor: q.Default}
	if c.cursor < 0 || c.cursor >= len(q.Choices) {
		c.cursor = 0
	}

	if c.closed(c.cursor) {
		c.cursor = c.next(c.cursor, 1)
	}

	return c
}

func (c chooser) closed(i int) bool {
	return i >= 0 && i < len(c.q.Choices) && c.q.Choices[i].Closed != ""
}

// next is the open choice after i in the direction by, or i when there is none.
func (c chooser) next(i, by int) int {
	for j := i + by; j >= 0 && j < len(c.q.Choices); j += by {
		if !c.closed(j) {
			return j
		}
	}

	return i
}

// key is one key. done says that the question is answered, or left.
func (c chooser) key(k tea.KeyMsg) (chooser, bool) {
	switch k.String() {
	case "up", "k", "shift+tab":
		c.cursor = c.next(c.cursor, -1)
	case "down", "j", "tab":
		c.cursor = c.next(c.cursor, 1)
	case "home", "g":
		c.cursor = c.next(-1, 1)
	case "end", "G":
		c.cursor = c.next(len(c.q.Choices), -1)
	case "enter", " ":
		if len(c.q.Choices) > 0 && !c.closed(c.cursor) {
			c.chosen = c.cursor
			return c, true
		}
	case "esc", "q", "ctrl+c", "left", "h":
		c.back = true
		return c, true
	default:
		// A digit still works: the numbered guide's habit.
		if r := k.Runes; k.Type == tea.KeyRunes && len(r) == 1 && r[0] >= '1' && r[0] <= '9' {
			if i := int(r[0] - '1'); i < len(c.q.Choices) && !c.closed(i) {
				c.cursor = i
			}
		}
	}

	return c, false
}

func (c chooser) Init() tea.Cmd { return nil }

func (c chooser) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		c.width = msg.Width
	case tea.KeyMsg:
		next, done := c.key(msg)
		if done {
			return next, tea.Quit
		}

		return next, nil
	}

	return c, nil
}

// View is the question; once answered, one line that says the answer.
func (c chooser) View() string {
	switch {
	case c.chosen >= 0:
		return green.Render("✓ ") + c.q.Title + " " + bright.Render(firstLine(c.q.Choices[c.chosen].Label)) + "\n"
	case c.back:
		return dim.Render("× "+c.q.Title+" (stopped)") + "\n"
	}

	return c.body(c.width) + "\n" + dim.Render("↑/↓ move · enter choose · esc back") + "\n"
}

// body is the question and its choices, without the keys: where the person
// is, then the question in a box, its title in the top edge.
func (c chooser) body(width int) string {
	if width <= 0 {
		width = 100
	}

	var b strings.Builder
	if c.q.Header != "" {
		b.WriteString(xansi.Truncate(crumbs(c.q.Header), width, "…") + "\n\n")
	}

	// A title of more than one line: the first is the box's title, the
	// rest is said in the box, as a note is.
	title, more, _ := strings.Cut(c.q.Title, "\n")
	var in strings.Builder
	for _, l := range strings.Split(strings.TrimSpace(more+"\n"+c.q.Note), "\n") {
		for _, part := range wrapWords(l, boxInner(width)) {
			in.WriteString(dim.Render(part) + "\n")
		}
	}

	if in.Len() > 0 {
		in.WriteString("\n")
	}

	for i, ch := range c.q.Choices {
		label, mark := ch.Label, "  "
		switch {
		case ch.Closed != "":
			label = dim.Render(label + "  (" + ch.Closed + ")")
		case i == c.cursor:
			mark, label = amber.Render("▸ "), amber.Render(label)
		}

		if i == c.q.Default && ch.Closed == "" {
			label += dim.Render("  (default)")
		}

		in.WriteString(mark + label + "\n")
		if ch.Hint != "" {
			in.WriteString("    " + dim.Render(ch.Hint) + "\n")
		}
	}

	b.WriteString(box(title, "", in.String(), width) + "\n")
	return b.String()
}

// crumbs draws a header such as "This machine › statefs-io › who acts": the
// last part lit, the rest faint.
func crumbs(header string) string {
	parts := strings.Split(header, " › ")
	for i := range parts {
		if i == len(parts)-1 {
			parts[i] = amber.Render(parts[i])
			continue
		}

		parts[i] = dim.Render(parts[i])
	}

	return strings.Join(parts, dim.Render(" › "))
}

// Choose asks q on the terminal, in place. It answers the index of the
// choice, or ErrBack. Any other error means the question could not be drawn
// here: the caller asks it as text then.
func Choose(q Question, in io.Reader, out io.Writer) (int, error) {
	if len(q.Choices) == 0 {
		return 0, errors.New("a question with no answers")
	}

	// No signal handler: in raw mode ctrl+c is a key, and the caller hears it
	// as ErrBack. The guide's own handler stays as it was.
	final, err := tea.NewProgram(newChooser(q), tea.WithInput(in), tea.WithOutput(out), tea.WithoutSignalHandler()).Run()
	if err != nil {
		return 0, err
	}

	c, _ := final.(chooser)
	if c.chosen < 0 {
		return 0, ErrBack
	}

	return c.chosen, nil
}
