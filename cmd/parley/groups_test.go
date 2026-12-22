package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/quantumwake/parley/internal/catalog"
)

// The words of a group are the old commands.
func TestTheWordsOfAGroup(t *testing.T) {
	for in, want := range map[string]string{
		"install":                            "setup auto",
		"install --verbose":                  "setup auto --verbose",
		"install codex":                      "setup codex",
		"accounts":                           "accounts",
		"accounts --verbose":                 "accounts --verbose",
		"accounts use b --session":           "profile use b --session",
		"accounts agent attach bot":          "agent attach bot",
		"accounts name plumb":                "participant plumb",
		"accounts roster add x --identity a": "roster add x --identity a",
		"account whoami":                     "whoami",
		"settings":                           "settings",
		"settings parley off --project":      "scope off --project",
		"settings record status":             "record status",
		"settings gates --gate x=y":          "config --gate x=y",
		"post c --text accounts":             "post c --text accounts",
	} {
		if got := strings.Join(groupArgs(strings.Fields(in)), " "); got != want {
			t.Errorf("%q is %q, want %q", in, got, want)
		}
	}
}

// Each word under accounts and settings is an old command that the catalog
// has, and each new spelling in the catalog is a word of its group.
func TestEveryWordIsACommand(t *testing.T) {
	for _, table := range []map[string][]string{accountsAlias, settingsAlias} {
		for word, old := range table {
			known := slices.ContainsFunc(catalog.Commands, func(c catalog.Command) bool {
				return strings.HasPrefix(c.Name+" ", strings.Join(old, " ")+" ")
			})
			if !known {
				t.Errorf("%s: %v is not a command", word, old)
			}
		}
	}

	for _, c := range catalog.Commands {
		words := strings.Fields(c.Name)
		if len(words) == 2 && (words[0] == "accounts" || words[0] == "settings") {
			table := accountsAlias
			if words[0] == "settings" {
				table = settingsAlias
			}

			if _, ok := table[words[1]]; !ok && c.Name != "accounts guide" { // the guide is accounts' own
				t.Errorf("parley %s is not a word of its group", c.Name)
			}
		}
	}

	if !slices.Contains(accountsWords(), "roster") {
		t.Error("the accounts words")
	}
}

// The help of a new spelling has the old command's help too.
func TestTheHelpOfANewSpelling(t *testing.T) {
	got := helpLines("accounts use")
	if !strings.Contains(got, "parley accounts use") || !strings.Contains(got, "parley profile use <name>") {
		t.Errorf("parley help accounts use:\n%s", got)
	}
}
