package main

// menu.go is how parley shows its commands to a person.
//
// On a terminal `parley` prints a short menu: the groups, and one plain line
// for each command (internal/catalog). `parley help <command>` is that
// command's part of the help text, and `parley help --all` is the whole text,
// both with colour. On a pipe nothing changed: scripts and agents still get
// the whole text, with no colour.

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/quantumwake/parley/internal/catalog"
	"github.com/quantumwake/parley/internal/termui"
)

// cmdHelp is `parley help [command | --all]`, and `parley` alone.
func cmdHelp(args []string, w io.Writer) {
	p := newPrinter(w)
	all := len(args) > 0 && (args[0] == "--all" || args[0] == "all")
	switch {
	case len(args) > 0 && !all && !isHelpFlag(args[0]):
		fmt.Fprint(w, styleHelp(p, helpFor(args)))
	case all || !p.Styled():
		fmt.Fprint(w, styleHelp(p, usageText()))
	default:
		menu(p)
	}
}

// helpFor is the help of the command that words name: its own lines when it
// is a subcommand, else every line of the command.
func helpFor(words []string) string {
	if c, _, ok := catalog.Find(words); ok {
		return helpLines(c.Name)
	}

	return helpLines(words[0])
}

// menu is the short list.
func menu(p *termui.Printer) {
	p.Line("%s %s  %s", p.Strong("parley"), strings.TrimSpace(version), "shared channels for coding agents and the people who run them")
	width := 0
	for _, c := range catalog.Commands {
		if !c.Advanced {
			width = max(width, len(c.Name)+len(c.Args)+1)
		}
	}

	for _, g := range catalog.Groups {
		p.Blank()
		p.Line("%s", p.Warning(g))
		for _, c := range catalog.Commands {
			if c.Group != g || c.Advanced {
				continue
			}

			pad := strings.Repeat(" ", width-len(c.Name)-len(c.Args)+1)
			p.Line("  %s %s%s%s", p.Accent(c.Name), p.Faint(c.Args), pad, c.Short)
		}
	}

	p.Next(
		termui.S("parley help <command>", "how one command works"),
		termui.S("parley help --all", "every command and flag"),
		termui.S("parley tui", "search and run commands: press :"),
	)
}

var (
	helpHeading = regexp.MustCompile(`^[A-Z][A-Z -]{3,}[A-Z]`)
	helpCommand = regexp.MustCompile(`^  parley( \S+)+`)
	helpFlag    = regexp.MustCompile(`--[a-z][a-z-]*`)
)

// styleHelp colours the help text and changes no letter of it.
func styleHelp(p *termui.Printer, text string) string {
	if !p.Styled() {
		return text
	}

	lines := strings.Split(text, "\n")
	for i, line := range lines {
		head := ""
		if h := helpHeading.FindString(line); h != "" {
			head, line = p.Warning(h), line[len(h):]
		} else if c := helpCommand.FindString(line); c != "" {
			head, line = "  "+p.Strong(c[2:]), line[len(c):]
		}

		lines[i] = head + helpFlag.ReplaceAllStringFunc(line, p.Accent)
	}

	return strings.Join(lines, "\n")
}

// unknownCommand says which command was not found, and the nearest ones.
func unknownCommand(w io.Writer, name string) {
	fmt.Fprintf(w, "parley: there is no command %q", name)
	var near []string
	for _, c := range catalog.Search(name) {
		if len(near) < 3 {
			near = append(near, "parley "+c.Name)
		}
	}

	if len(near) > 0 {
		fmt.Fprintf(w, ". Did you mean: %s", strings.Join(near, ", "))
	}

	fmt.Fprintln(w)
}
