package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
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
	for _, want := range []string{"╭─ Profiles on this machine", "╭─ Sign-in · ", "╭─ Names", "╭─ What you can press", "w who your agents act as", "s sign out"} {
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

// The ACCOUNTS tab fits the terminal: the tab bar, the Profiles title and the
// ▶ row are drawn on 80x24, and the tab names what it does not show. With
// many profiles the box is cut around ▶, wherever ▶ is.
func TestTheAccountsTabFitsTheTerminal(t *testing.T) {
	env := identitiesWorld(t)
	m := model{env: env, view: viewIdentities, width: 80, height: 24}.readAccounts()
	m.mach = machineView()
	view := xansi.Strip(m.View())
	if n := strings.Count(view, "\n") + 1; n > 24 {
		t.Fatalf("%d lines on a 24-row terminal: the top is cut:\n%s", n, view)
	}

	for _, l := range strings.Split(m.View(), "\n") {
		if w := xansi.StringWidth(l); w > 80 {
			t.Errorf("a line is %d wide on an 80-column terminal: %q", w, xansi.Strip(l))
		}
	}

	for _, want := range []string{"1 CHANNELS", "╭─ Profiles on this machine", "▶", "╭─ What you can press", "not shown here: Sign-in, Names"} {
		if !strings.Contains(view, want) {
			t.Errorf("80x24 does not show %q:\n%s", want, view)
		}
	}

	var many []idRow
	for i := range 40 {
		many = append(many, idRow{Profile: fmt.Sprintf("p%02d", i), Auth: "oidc", Directory: "https://d.example"})
	}

	m.ids = many
	for _, at := range []int{0, 1, 17, 38, 39} {
		m.cursor = at
		view := xansi.Strip(m.View())
		if n := strings.Count(view, "\n") + 1; n > 24 || !strings.Contains(view, fmt.Sprintf("▶      p%02d", at)) || !strings.Contains(view, "1 CHANNELS") {
			t.Errorf("cursor %d, %d lines:\n%s", at, n, view)
		}
	}

	// A sign-in that runs keeps its box on the screen.
	m.cursor, m.as.confirm = 0, true
	if view := xansi.Strip(m.View()); !strings.Contains(view, "╭─ Sign-in · ") || strings.Count(view, "\n")+1 > 24 {
		t.Errorf("a question in the Sign-in box:\n%s", view)
	}
}

// The machine is read in a command, never in Update: not on the tick; on
// opening the tab, which starts a loop; a newer loop ends the older one.
func TestTheMachineIsReadOffTheLoop(t *testing.T) {
	env := identitiesWorld(t)
	reads := 0
	old := machineNow
	machineNow = func() plugin.MachineView { reads++; return machineView() }
	t.Cleanup(func() { machineNow = old })

	m := model{env: env, view: viewIdentities}
	next, _ := m.Update(tickMsg{})
	if reads != 0 {
		t.Fatalf("the tick read the machine %d times", reads)
	}

	next, cmd := next.(model).goTab(1)
	if reads != 0 || cmd == nil {
		t.Fatalf("opening the tab: %d reads in Update, command %v", reads, cmd != nil)
	}

	msg := cmd().(machineMsg)
	next, due := next.(model).Update(msg)
	if reads != 1 || len(next.(model).mach.Profiles) == 0 || due == nil {
		t.Fatalf("after the reading: %d reads, %d profiles, next %v", reads, len(next.(model).mach.Profiles), due != nil)
	}

	// The tab opened again: the first loop's next reading is not due any more.
	newer, _ := next.(model).goTab(1)
	if _, again := newer.(model).Update(machineDueMsg{gen: msg.gen}); again != nil {
		t.Error("an old loop reads again")
	}

	if _, again := newer.(model).Update(machineMsg{mv: machineView(), gen: onceMachine}); again != nil {
		t.Error("a reading after r starts a loop")
	}
}

// After an organization is chosen, the cursor is on a profile row again.
func TestTheCursorComesBackFromTheOrganizations(t *testing.T) {
	env := identitiesWorld(t)
	m := model{env: env, view: viewIdentities}.readAccounts()
	m.as.orgsOpen, m.as.orgs, m.cursor = true, make([]plugin.Org, 6), 5
	next, _ := m.accountUpdate(accountDoneMsg{what: "organization x", out: "using x"})
	if got := next.(model); got.cursor != 0 || got.as.orgsOpen {
		t.Errorf("cursor %d, open %v", got.cursor, got.as.orgsOpen)
	}
}

// A folder whose .parley-profile names a profile that this machine does not
// have: the tab names the profile and the file, says what to do, and shows
// no "refused:" label.
func TestAFolderThatAsksForAMissingProfile(t *testing.T) {
	identitiesWorld(t)
	t.Setenv("PARLEY_PROFILE", "") // the world chooses kind; here the folder chooses
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, profile.ProjectFile), []byte("statefs-engineer\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dir)
	env := plugin.EnvFromProcess()
	if env.Profile.Err == nil {
		t.Fatalf("the missing profile was not refused: %+v %q", env.Profile, env.Profile.Label())
	}

	m := model{env: env, view: viewIdentities, width: 120, height: 60}.readAccounts()
	view := xansi.Strip(m.View())
	for _, want := range []string{"asked for here, and not on this machine", "╭─ Sign-in · statefs-engineer",
		"This folder (.parley-profile) asks for the profile statefs-engineer, and this machine has no", "n make a profile named statefs-engineer",
		"or remove .parley-profile: then the machine default is used",
		"p on another profile: use it in this project instead", "kind", "sso"} {
		if !strings.Contains(view, want) {
			t.Errorf("the tab does not say %q:\n%s", want, view)
		}
	}

	if strings.Contains(view, "refused:") {
		t.Errorf("the tab shows a refused: label:\n%s", view)
	}

	first := model{env: env, view: viewList}.opening()
	if first.view != viewIdentities || !strings.Contains(first.flash, "the profile statefs-engineer cannot be used here") {
		t.Errorf("the first screen: view %d, %q", first.view, first.flash)
	}
}
