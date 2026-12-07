package widget

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"
)

// Kinds are the post kinds a composer offers, in the order ctrl+t cycles
// them; a plain comment first, because it is the default. The Lodestar
// kinds (objective, assessment) take a dozen fields each and stay with
// the CLI.
var Kinds = []string{"comment", "question", "answer", "report", "status", "request", "claim", "move", "close"}

// Outcomes are how a close ends, in the order ctrl+o cycles them.
var Outcomes = []string{"resolved", "handed_over", "dropped"}

// Draft is what a composer holds: everything a post needs, and nothing
// about where it is sent. A caller keeps one per conversation and posts it
// through its own post path.
type Draft struct {
	Kind       string
	Text       string
	ReplyTo    string // the id of the post it answers, "" for none
	ReplyLabel string // how the answered post is named on screen
	Stage      string // request, claim: optional; move: required
	Subject    string // claim with no reply: what is being worked on
	Evidence   string // move: why it may leave the stage
	Outcome    string // close: one of Outcomes
}

// Empty reports whether the draft holds nothing a person typed.
func (d Draft) Empty() bool {
	return strings.TrimSpace(d.Text) == "" && d.Stage == "" && d.Subject == "" && d.Evidence == ""
}

// Action is what a key asked the composer's owner to do.
type Action int

const (
	ActionNone  Action = iota
	ActionSend         // ctrl+s: post the draft
	ActionClose        // esc: hide the composer; the draft is kept
)

// field is one input the composer shows for a kind.
type field int

const (
	fieldBody field = iota
	fieldStage
	fieldSubject
	fieldEvidence
)

// fieldsFor is the inputs a kind asks for beyond its body, in tab order.
func fieldsFor(kind string) []field {
	switch kind {
	case "request":
		return []field{fieldStage}
	case "claim":
		return []field{fieldSubject, fieldStage}
	case "move":
		return []field{fieldStage, fieldEvidence}
	}

	return nil
}

// Composer is a multi-line post editor: the body, the kind, and the
// fields that kind needs (a stage, an outcome, a subject, evidence),
// asked inline. It sends nothing itself: ctrl+s answers ActionSend and
// the owner posts Draft(). An error the owner reports (SetError) is shown
// under the editor, and the draft stays exactly as it was.
type Composer struct {
	theme    Theme
	body     textarea.Model
	inputs   map[field]*textinput.Model
	kind     int
	outcome  int
	focus    int // 0 = the body, then fieldsFor(kind)
	reply    string
	label    string
	author   string
	err      string
	sending  bool
	width    int
	bodyRows int
}

// NewComposer is a composer holding d, focused on its body.
func NewComposer(t Theme, d Draft) Composer {
	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.CharLimit = 0
	ta.MaxHeight = 1000
	ta.Prompt = "  "
	ta.Placeholder = "write markdown; enter is a new line, ctrl+s sends"
	ta.Cursor.SetMode(cursor.CursorStatic)
	ta.FocusedStyle.CursorLine = ta.FocusedStyle.CursorLine.UnsetBackground()
	ta.SetValue(d.Text)
	ta.Focus()

	c := Composer{theme: t, body: ta, inputs: map[field]*textinput.Model{}, reply: d.ReplyTo, label: d.ReplyLabel, bodyRows: 5}
	for f, v := range map[field]string{fieldStage: d.Stage, fieldSubject: d.Subject, fieldEvidence: d.Evidence} {
		in := textinput.New()
		in.Prompt = ""
		in.Cursor.SetMode(cursor.CursorStatic)
		in.SetValue(v)
		c.inputs[f] = &in
	}

	c.kind = max(indexOf(Kinds, d.Kind), 0)
	c.outcome = max(indexOf(Outcomes, d.Outcome), 0)
	c.SetSize(80, c.bodyRows)
	return c
}

// Draft is what the composer holds now.
func (c Composer) Draft() Draft {
	d := Draft{
		Kind: Kinds[c.kind], Text: c.body.Value(), ReplyTo: c.reply, ReplyLabel: c.label,
		Stage: c.value(fieldStage), Subject: c.value(fieldSubject), Evidence: c.value(fieldEvidence),
	}
	if d.Kind == "close" {
		d.Outcome = Outcomes[c.outcome]
	}

	return d
}

func (c Composer) value(f field) string {
	return strings.TrimSpace(c.inputs[f].Value())
}

// SetError shows err under the editor and ends the send in flight. The
// draft is not touched.
func (c *Composer) SetError(err string) {
	c.err, c.sending = err, false
}

// SetSending marks a send in flight: ctrl+s is ignored until it ends.
func (c *Composer) SetSending(on bool) {
	c.sending = on
	if on {
		c.err = ""
	}
}

// Sending reports whether a send is in flight.
func (c Composer) Sending() bool { return c.sending }

// SetAuthor names who the post goes out as, for the title.
func (c *Composer) SetAuthor(who string) { c.author = who }

// SetReply makes the draft answer id, named label on screen.
func (c *Composer) SetReply(id, label string) {
	c.reply, c.label = id, label
}

// SetSize fits the editor to width columns and a body of rows lines.
func (c *Composer) SetSize(width, rows int) {
	c.width, c.bodyRows = max(width, 20), max(rows, 2)
	c.body.SetWidth(c.width - 2)
	c.body.SetHeight(c.bodyRows)
	for _, in := range c.inputs {
		in.Width = max(c.width/4, 12)
	}
}

// Height is the lines View draws.
func (c Composer) Height() int {
	return 3 + c.bodyRows + len(c.errLines())
}

// Update takes a key (or any message the editor needs) and answers what
// the owner should do.
func (c Composer) Update(msg tea.Msg) (Composer, tea.Cmd, Action) {
	key, ok := msg.(tea.KeyMsg)
	if !ok {
		return c.forward(msg)
	}

	// While a send is in flight the draft is frozen: what is sent is what
	// is shown, and a success clears exactly that.
	if c.sending {
		return c, nil, ActionNone
	}

	// Keys are matched by type, never by String(): typed text arrives as
	// runes, and a burst of runes spelling "ctrl+s" has that String().
	switch key.Type {
	case tea.KeyCtrlS:
		return c, nil, ActionSend
	case tea.KeyEsc:
		return c, nil, ActionClose
	case tea.KeyCtrlT:
		c.kind = (c.kind + 1) % len(Kinds)
		return c.refocus(0), nil, ActionNone
	case tea.KeyCtrlO:
		c.outcome = (c.outcome + 1) % len(Outcomes)
		return c, nil, ActionNone
	case tea.KeyCtrlX:
		c.reply, c.label = "", ""
		return c, nil, ActionNone
	case tea.KeyTab:
		return c.refocus(c.focus + 1), nil, ActionNone
	case tea.KeyShiftTab:
		return c.refocus(c.focus - 1), nil, ActionNone
	}

	return c.forward(msg)
}

// forward hands a message to the focused input. A burst of typed runes
// goes over one rune at a time: the inputs match their own keys by
// String(), so a burst spelling "ctrl+t" would transpose two letters.
func (c Composer) forward(msg tea.Msg) (Composer, tea.Cmd, Action) {
	key, ok := msg.(tea.KeyMsg)
	if ok && key.Type == tea.KeyRunes && !key.Paste && len(key.Runes) > 1 {
		var cmds []tea.Cmd
		for _, r := range key.Runes {
			var cmd tea.Cmd
			c, cmd, _ = c.forward(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: key.Alt})
			cmds = append(cmds, cmd)
		}

		return c, tea.Batch(cmds...), ActionNone
	}

	f := c.focused()
	if f == fieldBody {
		var cmd tea.Cmd
		c.body, cmd = c.body.Update(msg)
		return c, cmd, ActionNone
	}

	in, cmd := c.inputs[f].Update(msg)
	c.inputs[f] = &in
	return c, cmd, ActionNone
}

// focused is the input keys go to.
func (c Composer) focused() field {
	fields := fieldsFor(Kinds[c.kind])
	if c.focus <= 0 || c.focus > len(fields) {
		return fieldBody
	}

	return fields[c.focus-1]
}

// refocus moves the focus to stop n, wrapping around the body and the
// kind's fields.
func (c Composer) refocus(n int) Composer {
	stops := len(fieldsFor(Kinds[c.kind])) + 1
	c.focus = ((n % stops) + stops) % stops
	c.body.Blur()
	for _, in := range c.inputs {
		in.Blur()
	}

	f := c.focused()
	if f == fieldBody {
		c.body.Focus()
		return c
	}

	c.inputs[f].Focus()
	return c
}

// View draws the composer: a title rule, the kind and its fields, the
// body, the keys, and the last send's error.
//
//	── new post · reply to bob: can someone take… ──────────
//	 kind ‹request› ctrl+t   stage [build      ]
//	   the body…
//	 ctrl+s send · tab next field · ctrl+x no reply · esc hide (kept)
//	 ✗ post request: …
func (c Composer) View() string {
	t := c.theme
	title := " new post "
	if c.reply != "" {
		title = " reply to " + c.label + " "
	}

	if c.author != "" {
		title += "· as " + c.author + " "
	}

	if c.sending {
		title += "· sending… "
	}

	head := xansi.Truncate(t.Accent().Render("──"+title), c.width, "…")
	head += t.Dim().Render(strings.Repeat("─", max(c.width-xansi.StringWidth(head), 0)))
	lines := []string{head, xansi.Truncate(c.fieldsLine(), c.width, "…"), c.body.View(), t.Dim().Render(xansi.Truncate(c.keys(), c.width, "…"))}
	for _, l := range c.errLines() {
		lines = append(lines, t.Accent().Render(l))
	}

	return strings.Join(lines, "\n")
}

// fieldsLine is the kind and the fields it asks for.
func (c Composer) fieldsLine() string {
	t := c.theme
	kind := Kinds[c.kind]
	parts := []string{" kind " + t.Strong().Render("‹"+kind+"›") + t.Dim().Render(" ctrl+t")}
	if kind == "close" {
		parts = append(parts, "outcome "+t.Strong().Render("‹"+Outcomes[c.outcome]+"›")+t.Dim().Render(" ctrl+o"))
	}

	for i, f := range fieldsFor(kind) {
		box := "[" + c.inputs[f].View() + "]"
		if c.focus == i+1 {
			box = t.Accent().Render("[") + c.inputs[f].View() + t.Accent().Render("]")
		}

		parts = append(parts, fieldName(f, kind)+" "+box)
	}

	return strings.Join(parts, "   ")
}

// fieldName says what a field is and, where it matters, whether it is
// required for this kind.
func fieldName(f field, kind string) string {
	switch f {
	case fieldStage:
		if kind == "move" {
			return "stage (required)"
		}

		return "stage"
	case fieldSubject:
		return "subject"
	case fieldEvidence:
		return "evidence"
	}

	return ""
}

// keys is the composer's hint line.
func (c Composer) keys() string {
	k := " ctrl+s send · ctrl+t kind"
	if len(fieldsFor(Kinds[c.kind])) > 0 {
		k += " · tab next field"
	}

	if c.reply != "" {
		k += " · ctrl+x not a reply"
	}

	return k + " · esc hide (the draft is kept)"
}

// errLines is the last error, wrapped to the width: it is shown whole,
// never cut, because it says what to fix.
func (c Composer) errLines() []string {
	if c.err == "" {
		return nil
	}

	return strings.Split(xansi.Wrap(fmt.Sprintf(" ✗ %s", c.err), c.width, " "), "\n")
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}

	return -1
}
