package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/plugin"
)

// Every line of a box is as wide as the box: a long line is cut, a short one
// is padded, and the title sits in the top edge.
func TestABoxIsOneWidth(t *testing.T) {
	out := box("Profiles", "a hint", "short\n"+strings.Repeat("x", 300)+"\n"+amber.Render("coloured"), 60)
	lines := strings.Split(out, "\n")
	if len(lines) != 5 || !strings.HasPrefix(xansi.Strip(lines[0]), "╭─ Profiles · a hint ─") || !strings.HasPrefix(xansi.Strip(lines[4]), "╰─") {
		t.Fatalf("the box:\n%s", xansi.Strip(out))
	}

	for _, l := range lines {
		if w := xansi.StringWidth(l); w != 60 {
			t.Errorf("a line is %d wide, not 60: %q", w, xansi.Strip(l))
		}
	}
}

// The ACCOUNTS tab has its four boxes. w opens "Who your agents act as" with
// the terminal; s and o say that a profile with keys has no sign-in.
func TestTheAccountsTabHasItsBoxesAndKeys(t *testing.T) {
	env := identitiesWorld(t)
	var asked []string
	var terminal bool
	m := model{env: env, view: viewIdentities, width: 120, height: 60, run: func(id string, args, _ []string, term bool) tea.Cmd {
		asked, terminal = args, term
		return nil
	}}.readAccounts()

	view := xansi.Strip(m.View())
	for _, want := range []string{"╭─ Profiles on this machine", "╭─ Sign-in · ", "╭─ Names", "╭─ Keys", "w who your agents act as", "s sign out"} {
		if !strings.Contains(view, want) {
			t.Errorf("the tab does not show %q:\n%s", want, view)
		}
	}

	next, _ := m.Update(key("w"))
	if strings.Join(asked, " ") != "accounts guide who" || !terminal {
		t.Errorf("w ran %v (terminal %v)", asked, terminal)
	}

	if plugin.UsesOIDC(env) {
		t.Skip("the world's profile signs in")
	}

	for _, k := range []string{"s", "o"} {
		next, _ = m.Update(key(k))
		if got := next.(model); got.as.confirm || got.as.orgsOpen || !strings.Contains(got.flash, "key") {
			t.Errorf("%s on a profile with keys: %+v %q", k, got.as, got.flash)
		}
	}
}
