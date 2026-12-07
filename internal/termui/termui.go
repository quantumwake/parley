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
}

// New is a Printer for w: styled when w is a terminal.
func New(w io.Writer) *Printer {
	f, ok := w.(*os.File)
	if !ok || !term.IsTerminal(f.Fd()) {
		return &Printer{w: w}
	}

	return newStyled(w, colorAllowed())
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
func (p *Printer) Fields(fields ...Field) {
	width := 0
	for _, f := range fields {
		if f.Value != "" && len(f.Key) > width {
			width = len(f.Key)
		}
	}

	for _, f := range fields {
		if f.Value == "" {
			continue
		}

		key := fmt.Sprintf("%-*s", width+1, f.Key+":")
		fmt.Fprintf(p.w, "  %s %s\n", p.faint(key), f.Value)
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
		line := "  " + p.cyan(fmt.Sprintf("%-*s", width, s.Cmd))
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

	fmt.Fprintln(p.w, "  "+p.faint(strings.TrimRight(strings.Join(head, "  "), " ")))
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
