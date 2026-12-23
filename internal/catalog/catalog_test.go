package catalog

import (
	"slices"
	"strings"
	"testing"
)

func names(cs []Command) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}

	return out
}

func TestSearchPutsTheBestFirst(t *testing.T) {
	for _, c := range []struct{ typed, first string }{
		{"pro", "accounts profile"},
		{"profile cr", "profile create"},
		{"list", "list"},
		{"create", "create"},
		{"browser", "login"},
		{"make channel", "create"},
		{"prfcr", "profile create"},
		{"  Profile   USE ", "profile use"},
		{"use pro", "accounts use"},
		{"setup auto", "setup auto"},
	} {
		got := Search(c.typed)
		if len(got) == 0 || got[0].Name != c.first {
			t.Errorf("%q: %v, want %s first", c.typed, names(got), c.first)
		}
	}

	if got := Search("zzz"); len(got) != 0 {
		t.Errorf("zzz: %v", names(got))
	}

	if got := Search(" "); len(got) != len(Commands) {
		t.Errorf("nothing typed: %d of %d", len(got), len(Commands))
	}
}

func TestFindTakesTheLongestName(t *testing.T) {
	for _, c := range []struct {
		line, name string
		rest       []string
		ok         bool
	}{
		{"profile create demo --use", "profile create", []string{"demo", "--use"}, true},
		{"scope off --project", "scope off", []string{"--project"}, true},
		{"scope", "scope", []string{}, true},
		{"setup auto", "setup auto", []string{}, true},
		{"setup claude", "setup", []string{"claude"}, true},
		{"profile", "", []string{"profile"}, false},
		{"", "", nil, false},
	} {
		got, rest, ok := Find(strings.Fields(c.line))
		if got.Name != c.name || ok != c.ok || !slices.Equal(rest, c.rest) {
			t.Errorf("%q: %q %q %v", c.line, got.Name, rest, ok)
		}
	}
}

// Every command has what the menu and the TUI draw, once.
func TestEveryCommandIsWhole(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range Commands {
		if c.Name == "" || c.Short == "" || !slices.Contains(Groups, c.Group) || seen[c.Name] {
			t.Errorf("not whole, or twice: %+v", c)
		}

		if len(c.Short) > 60 || strings.HasSuffix(c.Short, ".") {
			t.Errorf("%s: %q is not one short line", c.Name, c.Short)
		}

		seen[c.Name] = true
	}
}
