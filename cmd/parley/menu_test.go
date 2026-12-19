package main

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/internal/catalog"
	"github.com/quantumwake/parley/internal/termui"
)

// The menu and the help text list the same commands, so neither can miss
// one. INTERNAL and what follows it is for the hooks, not for a person.
func TestTheCatalogueAndTheHelpAgree(t *testing.T) {
	for _, c := range catalog.Commands {
		if helpLines(c.Name) == usageText() {
			t.Errorf("the help text has no `parley %s`", c.Name)
		}
	}

	people, _, _ := strings.Cut(usageText(), "\nINTERNAL")
	_, people, _ = strings.Cut(people, "\nPROFILES") // "parley help" is not in its own list
	for _, m := range regexp.MustCompile(`(?m)^  parley ([a-z][a-z-]*)( [a-z][a-z-]*)?`).FindAllStringSubmatch(people, -1) {
		if _, _, ok := catalog.Find(strings.Fields(m[1] + m[2])); !ok {
			t.Errorf("the catalogue has no `parley %s%s`", m[1], m[2])
		}
	}
}

// Off a terminal the help is the whole text, byte for byte, as before.
func TestPipedHelpIsTheWholeText(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"--all"}} {
		var b bytes.Buffer
		cmdHelp(args, &b)
		if b.String() != usageText() {
			t.Errorf("parley help %v on a pipe is not the help text", args)
		}
	}
}

func TestHelpForOneCommand(t *testing.T) {
	var b bytes.Buffer
	cmdHelp([]string{"profile", "create"}, &b)
	got := b.String()
	if !strings.Contains(got, "parley profile create") || strings.Contains(got, "parley profile list") || !strings.Contains(got, "--directory") {
		t.Fatalf("help for profile create:\n%s", got)
	}
}

func TestTheMenuOnATerminal(t *testing.T) {
	styled(t)
	var b bytes.Buffer
	cmdHelp(nil, &b)
	got := b.String()
	for _, want := range append([]string{"setup", "profile create <name>", "parley help --all", "parley tui"}, catalog.Groups...) {
		if !strings.Contains(got, want) {
			t.Errorf("the menu does not say %q:\n%s", want, got)
		}
	}

	if n := strings.Count(got, "\n"); n > 60 {
		t.Errorf("the menu has %d lines", n)
	}
}

// Colour changes no letter.
func TestStyledHelpIsTheSameText(t *testing.T) {
	out := styleHelp(termui.NewStyled(&bytes.Buffer{}, true), usageText())
	if !strings.Contains(out, "\x1b[") {
		t.Fatal("no colour")
	}

	if xansi.Strip(out) != usageText() {
		t.Fatal("the coloured help is not the same text")
	}
}

func TestAnUnknownCommandNamesTheNearest(t *testing.T) {
	var b bytes.Buffer
	unknownCommand(&b, "chanels")
	unknownCommand(&b, "prof")
	if got := b.String(); !strings.Contains(got, `no command "chanels"`) || !strings.Contains(got, "parley profile list") {
		t.Fatal(got)
	}
}

// `parley <command> <sub> --help` is the help of that subcommand.
func TestHelpOfASubcommand(t *testing.T) {
	got, ok := commandHelp([]string{"profile", "remove", "--help"})
	if !ok || !strings.Contains(got, "parley profile remove") || strings.Contains(got, "parley profile list") {
		t.Fatalf("%v\n%s", ok, got)
	}
}
