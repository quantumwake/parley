package main

// menu.go is how parley shows its commands.
//
// `parley` and `parley help` print the basic commands, one plain line each.
// `parley help --advanced` prints every command, in groups, and `parley help
// --default --advanced` makes that this user's list. `parley help <command>`
// is that command's part of the help text, and `parley help --all` is the
// whole text. Only a terminal gets colour.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/quantumwake/parley/internal/catalog"
	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/profile"
)

// listing is which list of the commands to print.
type listing string

const (
	listBasic    listing = "--basic"
	listAdvanced listing = "--advanced"
	listAll      listing = "--all" // the whole help text
)

// listWord says whether an argument chooses a list, so `parley --advanced` is
// `parley help --advanced`.
func listWord(a string) bool {
	return a == string(listBasic) || a == string(listAdvanced) || a == "--default"
}

// cmdHelp is `parley help [command | --basic | --advanced | --all]`, with
// --default to keep the choice, and `parley` alone.
func cmdHelp(args []string, w io.Writer) error {
	p := newPrinter(w)
	var which listing
	keep := false
	for i, a := range args {
		switch {
		case a == "--default":
			keep = true
		case a == "all":
			which = listAll
		case listWord(a), a == string(listAll):
			which = listing(a)
		case isHelpFlag(a):
		case i == 0:
			if ownHelp(a) == "" {
				if one := strings.TrimSuffix(a, "s"); ownHelp(one) != "" {
					args = append([]string{one}, args[1:]...) // "profiles" is "profile"
				} else {
					return fmt.Errorf("there is no command %q in the help%s. See all of them: parley help --advanced", a, didYouMean(a))
				}
			}

			fmt.Fprint(w, styleHelp(p, helpFor(args)))
			return nil
		default:
			return fmt.Errorf("help: unexpected %q", a)
		}
	}

	if keep {
		if which != listBasic && which != listAdvanced {
			return errors.New("help --default needs --basic or --advanced: parley help --default --advanced")
		}

		if err := keepListing(which); err != nil {
			return err
		}
	}

	if which == "" {
		which = keptListing()
	}

	switch which {
	case listAll:
		fmt.Fprint(w, styleHelp(p, usageText()))
	case listAdvanced:
		advancedMenu(p)
	default:
		basicMenu(p)
	}

	return nil
}

// advancedFile is there when this user's list is the advanced one.
func advancedFile() string { return filepath.Join(profile.Home(), "help-advanced") }

func keptListing() listing {
	if _, err := os.Stat(advancedFile()); err == nil {
		return listAdvanced
	}

	return listBasic
}

func keepListing(which listing) error {
	if which == listAdvanced {
		if err := os.MkdirAll(profile.Home(), 0o700); err != nil {
			return err
		}

		return os.WriteFile(advancedFile(), nil, 0o600)
	}

	if err := os.Remove(advancedFile()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return nil
}

// helpFor is the help of the command that words name: its own lines when it
// is a subcommand, else every line of the command.
func helpFor(words []string) string {
	if c, _, ok := catalog.Find(words); ok {
		return helpLines(c.Name)
	}

	return helpLines(words[0])
}

// basicMenu is the commands that most people need.
func basicMenu(p *termui.Printer) {
	menuHead(p)
	p.Blank()
	menuLines(p, func(c catalog.Command) bool { return c.Basic })
	p.Blank()
	p.Line("more: %s   one command: %s", p.Strong("parley help --advanced"), p.Strong("parley help <command>"))
}

// advancedMenu is every command, in groups.
func advancedMenu(p *termui.Printer) {
	menuHead(p)
	for _, g := range catalog.Groups {
		p.Blank()
		p.Line("%s", p.Warning(g))
		menuLines(p, func(c catalog.Command) bool { return c.Group == g })
	}

	p.Blank()
	p.Line("one command: %s   every flag: %s   search and run: %s, then :", p.Strong("parley help <command>"), p.Strong("parley help --all"), p.Strong("parley tui"))
	if keptListing() == listAdvanced {
		p.Line("to see the short list by default: %s", p.Strong("parley help --default --basic"))
	} else {
		p.Line("to see this list by default: %s", p.Strong("parley help --default --advanced"))
	}
}

func menuHead(p *termui.Printer) {
	p.Line("%s %s  %s", p.Strong("parley"), strings.TrimSpace(version), "shared channels for coding agents and the people who run them")
}

// menuLines is one line for each command that show takes.
func menuLines(p *termui.Printer, show func(catalog.Command) bool) {
	cmds := slices.DeleteFunc(slices.Clone(catalog.Commands), func(c catalog.Command) bool { return !show(c) })
	width := 0
	for _, c := range cmds {
		width = max(width, len(c.Name)+len(c.Args))
	}

	for _, c := range cmds {
		pad := strings.Repeat(" ", width-len(c.Name)-len(c.Args)+2)
		p.Line("  %s %s%s%s", p.Accent(c.Name), p.Faint(c.Args), pad, c.Short)
	}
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
	name = enroll.Hide(name) // a link that was pasted without its command
	fmt.Fprintf(w, "parley: there is no command %q%s\n", name, didYouMean(name))
}

// didYouMean is the nearest commands, or "".
func didYouMean(name string) string {
	var near []string
	for _, c := range catalog.Search(name) {
		if len(near) < 3 {
			near = append(near, "parley "+c.Name)
		}
	}

	if len(near) == 0 {
		return ""
	}

	return ". Did you mean: " + strings.Join(near, ", ")
}
