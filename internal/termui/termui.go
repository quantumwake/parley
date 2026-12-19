// Package termui prints parley's human output: a heading, aligned
// key: value fields, tables with column headers, success and warning
// lines, and the next steps to run.
//
// Problem: the output of login, profile create, enroll and the list
// commands was plain lines that were hard to scan. Scripts, agents and
// tests also read that output, so it cannot just change.
//
// Decision: two modes, chosen once per writer.
//
//   - Styled, when the writer is a terminal. Headings, aligned fields,
//     tables with headers, a check mark on success, "!" on a warning, and a
//     "Next" block. Colour only when NO_COLOR is unset and TERM is not
//     "dumb"; without colour the layout and symbols stay.
//   - Plain, for everything else (a pipe, a file, a test, an agent's
//     shell). A command keeps printing exactly what it printed before this
//     package existed. Callers write the plain form themselves, so the
//     bytes a script reads do not depend on this package.
//
// Callers ask Styled() and print the styled form through a Printer; the
// plain form stays at the call site. termenv (already a dependency, through
// the TUI) supplies the colour profile.
package termui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/muesli/termenv"
)

// The symbols. They are plain text, so a terminal without colour shows
// them too.
const (
	markOK   = "✓"
	markWarn = "!"
	markErr  = "✗"
	markCur  = "*" // the row in use, as the plain lists mark it
)

// Printer writes styled output to one writer.
type Printer struct {
	w      io.Writer
	styled bool
	out    *termenv.Output // nil without colour
	width  int             // the terminal's columns, 0 when not known
}

// New is a Printer for w: styled when w is a terminal.
func New(w io.Writer) *Printer {
	f, ok := w.(*os.File)
	if !ok || !term.IsTerminal(f.Fd()) {
		return &Printer{w: w}
	}

	p := newStyled(w, colorAllowed())
	p.width, _, _ = term.GetSize(f.Fd())
	return p
}

// NewStyled is a styled Printer whatever w is, with or without colour. Tests
// use it to see the styled form.
func NewStyled(w io.Writer, color bool) *Printer { return newStyled(w, color) }

func newStyled(w io.Writer, color bool) *Printer {
	p := &Printer{w: w, styled: true}
	if color {
		p.out = termenv.NewOutput(w, termenv.WithProfile(termenv.ANSI))
	}

	return p
}

// colorAllowed is false when NO_COLOR is set to anything but "" (no-color.org)
// or TERM is "dumb".
func colorAllowed() bool {
	return os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}

// Styled reports whether this Printer prints the styled form. When it is
// false the caller prints its plain form instead.
func (p *Printer) Styled() bool { return p.styled }

// The styles. Each is the identity without colour.
func (p *Printer) paint(s string, color termenv.Color, bold, faint bool) string {
	if p.out == nil {
		return s
	}

	st := p.out.String(s)
	if color != nil {
		st = st.Foreground(color)
	}

	if bold {
		st = st.Bold()
	}

	if faint {
		st = st.Faint()
	}

	return st.String()
}

func (p *Printer) bold(s string) string  { return p.paint(s, nil, true, false) }
func (p *Printer) faint(s string) string { return p.paint(s, nil, false, true) }
func (p *Printer) green(s string) string { return p.paint(s, termenv.ANSIGreen, true, false) }
func (p *Printer) amber(s string) string { return p.paint(s, termenv.ANSIYellow, true, false) }
func (p *Printer) red(s string) string   { return p.paint(s, termenv.ANSIRed, true, false) }
func (p *Printer) cyan(s string) string  { return p.paint(s, termenv.ANSICyan, false, false) }

// key is a label: a field's name or a column's header. It has a colour, not
// the faint style: on many terminals faint text is hard to read.
func (p *Printer) key(s string) string { return p.cyan(s) }

// Line prints one line as it is.
func (p *Printer) Line(format string, a ...any) { fmt.Fprintf(p.w, format+"\n", a...) }

// Blank prints an empty line.
func (p *Printer) Blank() { fmt.Fprintln(p.w) }

// Heading is a section title.
func (p *Printer) Heading(title string) { fmt.Fprintln(p.w, p.bold(title)) }

// Success is one line that says a thing was done.
func (p *Printer) Success(format string, a ...any) {
	fmt.Fprintf(p.w, "%s %s\n", p.green(markOK), fmt.Sprintf(format, a...))
}

// Warn is one line that needs the reader's attention.
func (p *Printer) Warn(format string, a ...any) {
	fmt.Fprintf(p.w, "%s %s\n", p.amber(markWarn), fmt.Sprintf(format, a...))
}

// Field is one key: value line of a Fields block.
type Field struct{ Key, Value string }

// F is a Field.
func F(key, value string) Field { return Field{key, value} }

// Fields prints key: value lines with the values in one column. A Field
// with an empty Value is left out.
func (p *Printer) Fields(fields ...Field) { p.fields(keyWidth(fields), fields) }

func (p *Printer) fields(width int, fields []Field) {
	for _, f := range fields {
		if f.Value == "" {
			continue
		}

		key := fmt.Sprintf("%-*s", width+1, f.Key+":")
		fmt.Fprintf(p.w, "  %s %s\n", p.key(key), f.Value)
	}
}

// keyWidth is the longest key of the fields that are printed.
func keyWidth(fields []Field) int {
	width := 0
	for _, f := range fields {
		if f.Value != "" {
			width = max(width, len(f.Key))
		}
	}

	return width
}

// Section is a titled block of fields.
type Section struct {
	Title  string
	Fields []Field
}

// Sections prints titled blocks with an empty line before each. The values
// of all blocks are in one column. A block with nothing to print is left
// out.
func (p *Printer) Sections(sections ...Section) {
	width := 0
	for _, s := range sections {
		width = max(width, keyWidth(s.Fields))
	}

	for _, s := range sections {
		if keyWidth(s.Fields) == 0 {
			continue
		}

		p.Blank()
		p.Heading(s.Title)
		p.fields(width, s.Fields)
	}
}

// Step is one command of a Next block, and what it does.
type Step struct{ Cmd, Note string }

// S is a Step.
func S(cmd, note string) Step { return Step{cmd, note} }

// Next prints the commands to run next, aligned, under a "Next" heading.
func (p *Printer) Next(steps ...Step) {
	if len(steps) == 0 {
		return
	}

	width := 0
	for _, s := range steps {
		width = max(width, len(s.Cmd))
	}

	p.Blank()
	p.Heading("Next")
	for _, s := range steps {
		line := "  " + p.bold(fmt.Sprintf("%-*s", width, s.Cmd))
		if s.Note != "" {
			line += "  " + p.faint(s.Note)
		}

		fmt.Fprintln(p.w, strings.TrimRight(line, " "))
	}
}

// Table prints rows under column headers, each column as wide as its
// widest cell. current marks the row in use ("*" in front of it, and
// bold), or -1 for none. Cells may hold colour; widths are measured
// without it.
func (p *Printer) Table(headers []string, rows [][]string, current int) {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = len(h)
	}

	for _, r := range rows {
		for i := range min(len(r), len(widths)) {
			widths[i] = max(widths[i], ansi.StringWidth(r[i]))
		}
	}

	head := make([]string, len(headers))
	for i, h := range headers {
		head[i] = pad(h, widths[i])
	}

	fmt.Fprintln(p.w, "  "+p.key(strings.TrimRight(strings.Join(head, "  "), " ")))
	for n, r := range rows {
		cells := make([]string, len(r))
		for i, c := range r {
			if i < len(widths) {
				c = pad(c, widths[i])
			}

			cells[i] = c
		}

		line := strings.TrimRight(strings.Join(cells, "  "), " ")
		if n == current {
			fmt.Fprintln(p.w, p.green(markCur)+" "+p.bold(line))
			continue
		}

		fmt.Fprintln(p.w, "  "+line)
	}
}

// Faint is s dimmed, for a cell or a note.
func (p *Printer) Faint(s string) string { return p.faint(s) }

// Warning is s in the warning colour, for a cell.
func (p *Printer) Warning(s string) string { return p.amber(s) }

// Good is s in the colour of a good state, for a cell.
func (p *Printer) Good(s string) string { return p.green(s) }

// Bad is s in the colour of an error, for a cell.
func (p *Printer) Bad(s string) string { return p.red(s) }

// Strong is s in bold, for a name.
func (p *Printer) Strong(s string) string { return p.bold(s) }

// Accent is s in the colour of a label: a command or a flag in running text.
func (p *Printer) Accent(s string) string { return p.cyan(s) }

// WithNote is a value whose explanation in parentheses, "value (why)", is
// dimmed, so that the value itself stands out.
func (p *Printer) WithNote(s string) string {
	value, note, ok := strings.Cut(s, " (")
	if !ok || value == "" || !strings.HasSuffix(s, ")") {
		return s
	}

	return value + " " + p.faint("("+note)
}

// defaultWidth is the line length used when the terminal does not say its own.
const defaultWidth = 100

// minLast is the room the last column of a ListTable always has.
const minLast = 20

// ListTable is a Table for text other people wrote, such as a channel's
// description: every cell is one plain line, and the last column is cut to
// the terminal's width. style paints a cell after that, or is nil.
func (p *Printer) ListTable(headers []string, rows [][]string, style func(row, col int, s string) string) {
	room := p.width
	if room <= 0 {
		room = defaultWidth
	}

	last := len(headers) - 1
	out := make([][]string, len(rows))
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = len(h)
	}

	for n, r := range rows {
		out[n] = make([]string, len(r))
		for i, c := range r {
			out[n][i] = OneLine(c)
			widths[i] = max(widths[i], ansi.StringWidth(out[n][i]))
		}
	}

	room -= 2 // the mark in front of each row
	for _, w := range widths[:last] {
		room -= w + 2
	}

	for n, r := range out {
		r[last] = ansi.Truncate(r[last], max(room, minLast), "…")
		if style == nil {
			continue
		}

		for i := range r {
			r[i] = style(n, i, r[i])
		}
	}

	p.Table(headers, out, -1)
}

// OneLine is s on one line, with no escape code and no character that is
// not visible: such text could hide or forge a part of the output.
func OneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}

		return r
	}, ansi.Strip(s))
	return strings.Join(strings.Fields(s), " ")
}

// pad is s padded with spaces to width, measured without colour codes.
func pad(s string, width int) string {
	if n := ansi.StringWidth(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}

	return s
}

// Error prints a command's error the way main does: "parley: <err>" on a
// pipe, and with a red cross on a terminal.
func Error(w io.Writer, err error) {
	p := New(w)
	if !p.Styled() {
		fmt.Fprintln(w, "parley:", err)
		return
	}

	fmt.Fprintf(w, "%s %s %v\n", p.red(markErr), p.bold("parley:"), err)
}
