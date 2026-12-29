package main

import (
	"bytes"
	"os"
	"regexp"
	"slices"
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

func help(t *testing.T, args ...string) string {
	t.Helper()
	var b bytes.Buffer
	if err := cmdHelp(args, &b); err != nil {
		t.Fatal(err)
	}

	return b.String()
}

func TestHelpAllIsTheWholeText(t *testing.T) {
	if help(t, "--all") != usageText() {
		t.Error("parley help --all on a pipe is not the help text")
	}
}

// listed is the commands that a menu shows.
func listed(menu string) []string {
	var out []string
	for _, line := range strings.Split(menu, "\n") {
		if words := strings.Fields(line); strings.HasPrefix(line, "  ") {
			c, _, _ := catalog.Find(words)
			out = append(out, c.Name)
		}
	}

	return out
}

// The short list is short, and each list says how to reach the other.
func TestTheTwoLists(t *testing.T) {
	isolatedProfiles(t)
	for _, args := range [][]string{nil, {"--help"}, {"--basic"}} {
		want := []string{"login", "accounts", "status", "install", "list", "join", "read", "post", "work", "arm", "disarm"}
		if got := help(t, args...); !slices.Equal(listed(got), want) || !strings.Contains(got, "more: parley help --advanced") {
			t.Errorf("parley help %v:\n%s", args, got)
		}
	}

	var every []string
	for _, c := range catalog.Commands {
		if !c.Old {
			every = append(every, c.Name)
		}
	}

	got := listed(help(t, "--advanced"))
	slices.Sort(got)
	slices.Sort(every)
	if !slices.Equal(got, every) {
		t.Errorf("the advanced list has %d commands of %d", len(got), len(every))
	}
}

// --default keeps the choice for this user, until it is changed back.
func TestTheListThatTheUserKeeps(t *testing.T) {
	isolatedProfiles(t)
	long, short := help(t, "--advanced"), help(t)
	help(t, "--default", "--advanced")
	if got := help(t); !slices.Equal(listed(got), listed(long)) || !strings.Contains(got, "--default --basic") {
		t.Errorf("after --default --advanced:\n%s", got)
	}

	if got := help(t, "--basic"); got != short || len(listed(help(t))) != len(listed(long)) {
		t.Errorf("--basic alone changed the default, or is not the short list:\n%s", got)
	}

	for range 2 {
		if help(t, "--basic", "--default"); help(t) != short {
			t.Error("--default --basic did not go back")
		}
	}

	for _, args := range [][]string{{"--default"}, {"--default", "--all"}, {"--advanced", "post"}} {
		if err := cmdHelp(args, &bytes.Buffer{}); err == nil {
			t.Errorf("parley help %v is taken", args)
		}
	}
}

// Each command that parley starts is in the help, or is one that only parley
// itself calls. So a new command cannot be missing from the lists.
func TestEveryCommandIsListed(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}

	_, body, _ := strings.Cut(string(src), "switch os.Args[1] {")
	body, _, ok := strings.Cut(body, "\n	default:")
	if !ok {
		t.Fatal("cannot find the commands in main.go")
	}

	internal := []string{"hook", "listen", "console", "conversation", "daemon", "cleanup-conformance", "fakedir", "presence", "mcp", "upgrade-check", "bg-run"}
	for _, m := range regexp.MustCompile(`(?m)^	case "([a-z-]+)"(.*):$`).FindAllStringSubmatch(body, -1) {
		names := []string{m[1]}
		if m[1] == "create" { // the channel commands share one line; elsewhere the others are other spellings
			names = strings.FieldsFunc(m[1]+m[2], func(r rune) bool { return strings.ContainsRune(`", `, r) })
		}

		for _, name := range names {
			known := slices.ContainsFunc(catalog.Commands, func(c catalog.Command) bool { return strings.Fields(c.Name)[0] == name })
			if known == slices.Contains(internal, name) {
				t.Errorf("parley %s: in the list %v", name, known)
			}
		}
	}
}

func TestHelpForOneCommand(t *testing.T) {
	got := help(t, "profile", "create")
	if !strings.Contains(got, "parley profile create") || strings.Contains(got, "parley profile list") || !strings.Contains(got, "--directory") {
		t.Fatalf("help for profile create:\n%s", got)
	}
}

// A name that is no command is an error, not the whole text.
func TestHelpForNoCommand(t *testing.T) {
	var b bytes.Buffer
	if err := cmdHelp([]string{"nosuchcmd"}, &b); err == nil || !strings.Contains(err.Error(), `no command "nosuchcmd"`) || b.Len() > 0 {
		t.Errorf("parley help nosuchcmd: %v\n%s", err, b.String())
	}

	if help(t, "profiles", "create") != help(t, "profile", "create") {
		t.Error("parley help profiles create is not the help for profile create")
	}

	for _, c := range catalog.Commands {
		if help(t, strings.Fields(c.Name)...) == usageText() {
			t.Errorf("parley help %s is the whole text", c.Name)
		}
	}
}

func TestTheMenusOnATerminal(t *testing.T) {
	isolatedProfiles(t)
	styled(t)
	if got := xansi.Strip(help(t)); !strings.Contains(got, "accounts ") || strings.Count(got, "\n") > 18 {
		t.Errorf("the short menu:\n%s", got)
	}

	got := xansi.Strip(help(t, "--advanced"))
	for _, want := range append([]string{"accounts agent create|attach|list|remove", "parley help --all", "parley tui"}, catalog.Groups...) {
		if !strings.Contains(got, want) {
			t.Errorf("the menu does not say %q:\n%s", want, got)
		}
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
	if got := b.String(); !strings.Contains(got, `no command "chanels"`) || !strings.Contains(got, "parley accounts profile") {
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
