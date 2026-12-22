package tui

import (
	"errors"
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/plugin"
)

var (
	down  = tea.KeyMsg{Type: tea.KeyDown}
	up    = tea.KeyMsg{Type: tea.KeyUp}
	enter = tea.KeyMsg{Type: tea.KeyEnter}
	esc   = tea.KeyMsg{Type: tea.KeyEsc}
)

// whoActs is the question of who acts, as the guide asks it.
func whoActs() Question {
	return Question{
		Header: "This machine › krasaee-statefs-io › who acts",
		Title:  "Who acts in your agent sessions?",
		Note:   "An agent of its own is safer: you can end it alone, and its posts have its name.",
		Choices: []Choice{
			{Label: "A new agent", Hint: "It has its own seat and key, and it is tied to you"},
			{Label: "statefs.ai", Closed: "not available yet"},
			{Label: "An agent that I have"},
			{Label: "My own account"},
		},
	}
}

// The default is chosen before the first key; arrows and j/k move past a
// closed choice; enter answers; the answer stays as one line.
func TestChooseMovesAndAnswers(t *testing.T) {
	c := newChooser(whoActs())
	if c.cursor != 0 {
		t.Fatalf("the cursor starts at %d", c.cursor)
	}

	view := xansi.Strip(c.View())
	for _, want := range []string{"This machine › krasaee-statefs-io › who acts", "Who acts in your agent sessions?", "An agent of its own is safer",
		"▸ A new agent  (default)", "It has its own seat and key", "statefs.ai  (not available yet)", "↑/↓ move · enter choose · esc back"} {
		if !strings.Contains(view, want) {
			t.Errorf("the question does not show %q:\n%s", want, view)
		}
	}

	c, _ = c.key(down)
	if c.cursor != 2 {
		t.Fatalf("down went to %d, not past the closed choice to 2", c.cursor)
	}

	c, _ = c.key(key("j"))
	c, _ = c.key(key("j")) // the last one stays
	c, _ = c.key(key("k"))
	if c.cursor != 2 {
		t.Fatalf("j, j, k went to %d", c.cursor)
	}

	c, done := c.key(enter)
	if !done || c.chosen != 2 {
		t.Fatalf("enter: done %v, chosen %d", done, c.chosen)
	}

	if got := xansi.Strip(c.View()); got != "✓ Who acts in your agent sessions? An agent that I have\n" {
		t.Errorf("the answer reads %q", got)
	}
}

// esc and q go back; a closed choice is never chosen, by enter or a digit.
func TestChooseGoesBackAndKeepsClosedChoicesClosed(t *testing.T) {
	for _, k := range []tea.KeyMsg{esc, key("q"), {Type: tea.KeyCtrlC}} {
		c, done := newChooser(whoActs()).key(k)
		if !done || !c.back || c.chosen != -1 {
			t.Errorf("%s: done %v, back %v, chosen %d", k, done, c.back, c.chosen)
		}
	}

	q := whoActs()
	q.Default = 1 // closed: the next open one is chosen first
	c := newChooser(q)
	if c.cursor != 2 {
		t.Fatalf("a closed default starts at %d", c.cursor)
	}

	c, _ = c.key(key("2"))
	if c.cursor != 2 {
		t.Fatalf("the digit of a closed choice moved to %d", c.cursor)
	}

	c, _ = c.key(key("4"))
	c, done := c.key(enter)
	if !done || c.chosen != 3 {
		t.Fatalf("4 then enter: %v %d", done, c.chosen)
	}
}

// machineView is a machine with a person's sign-in (the default, with a live
// session that is this one), an agent's two keys, and a roster.
func machineView() plugin.MachineView {
	me := plugin.LiveSession{RunningSession: plugin.RunningSession{ID: "4f1c9a2e-77", Program: "claude-code", Handle: "reviewer"}, Ref: "krasaee-statefs-io"}
	other := plugin.LiveSession{RunningSession: plugin.RunningSession{ID: "9ab0c3d1-11", Program: "codex"}}
	r := plugin.Roster{Participants: map[string]plugin.RosterEntry{
		"reviewer": {Identities: []string{"krasaee-statefs-io"}},
		"builder":  {Identities: []string{"shop-agent", "shop-agent/ci"}},
	}}
	return plugin.MachineView{
		Default: "krasaee-statefs-io",
		Profiles: []plugin.ProfileView{
			{Name: "krasaee-statefs-io", Directory: "https://directory.statefs.io", Auth: "oidc", Tenant: "acme", Default: true, SignedIn: true,
				Identities: []plugin.IdentityView{{Name: "sign-in", Username: "kasra", Ref: "krasaee-statefs-io", Sessions: []plugin.LiveSession{me}}}},
			{Name: "shop-agent", Directory: "https://directory.statefs.io/", Auth: "keypair", Tenant: "acme",
				Identities: []plugin.IdentityView{{Name: "default", Username: "shop-agent", Ref: "shop-agent"}, {Name: "ci", Username: "shop-ci", Ref: "shop-agent/ci"}}},
			{Name: "home-lab", Directory: "http://directory.lab.localhost:8494", Auth: "oidc",
				Identities: []plugin.IdentityView{{Name: "sign-in", Ref: "home-lab"}}},
		},
		Roster: r, HasRoster: true,
		Sessions: []plugin.LiveSession{me, other},
	}
}

// The tree: every profile, local, with its directory as the one remote part;
// the keys of each; live sessions under the key they act as; the roster.
func TestTheTreeOfThisMachine(t *testing.T) {
	tree := xansi.Strip(MachineTree(machineView(), "4f1c9a2e-77", 140))
	for _, want := range []string{
		"├─ krasaee-statefs-io  [local]  your sign-in · machine default",
		"│   directory directory.statefs.io (remote) · organization acme",
		"│   └─ sign-in  kasra  sign-in, kept here",
		"● reviewer  claude-code 4f1c9a2e  ← this session",
		"├─ shop-agent          [local]  agent keys",
		"│   ├─ default  shop-agent  key [local]",
		"│   └─ ci       shop-ci  key [local]",
		"└─ home-lab            [local]  your sign-in · signed out",
		"directory directory.lab.localhost:8494 (remote)",
		"Roster  [local]",
		"builder  → shop-agent, shop-agent/ci  free",
		"reviewer → krasaee-statefs-io  used by claude-code 4f1c9a2e ← this session",
		"Other live sessions",
		"no name  codex 9ab0c3d1",
	} {
		if !strings.Contains(tree, want) {
			t.Errorf("the tree does not show %q:\n%s", want, tree)
		}
	}

	empty := xansi.Strip(MachineTree(plugin.MachineView{}, "", 100))
	if !strings.Contains(empty, "no profile yet: choose Sign in below") || !strings.Contains(empty, "no names yet") {
		t.Errorf("an empty machine:\n%s", empty)
	}
}

// The full-screen guide: setup's own question first and chosen; enter runs the
// action with the terminal; q leaves; an action's end reads the tree again.
func TestTheGuideOfThisMachine(t *testing.T) {
	loads := 0
	load := func() plugin.MachineView { loads++; return machineView() }
	var ran []string
	h := hub{a: newAccounts(load, "", AccountActions(true, true), ActSetup), cfg: AccountsConfig{Do: func(id string) error { ran = append(ran, id); return nil }}}
	h.a.width, h.a.height = 120, 60
	view := xansi.Strip(h.View())
	for _, want := range []string{"This machine  profiles, keys and names live here", "What do you want to do?", "▸ Set up this machine", "Sign in                       sign in again to a profile here",
		"Use a profile                 for this machine, this project, or this terminal session", "Make an agent", "Use an agent you have", "Use an enrollment link",
		"Roster: add or remove a name", "Sign out", "Quit", "↑/↓ move · enter do it · q quit", "home-lab"} {
		if !strings.Contains(view, want) {
			t.Errorf("the guide does not show %q:\n%s", want, view)
		}
	}

	next, _ := h.Update(down)
	next, _ = next.(hub).Update(down)
	next, cmd := next.(hub).Update(enter)
	h = next.(hub)
	if cmd == nil || h.a.actions[h.a.cursor].ID != ActUse {
		t.Fatalf("enter on %q gave no command", h.a.actions[h.a.cursor].ID)
	}

	next, _ = h.Update(actedMsg{id: ActUse})
	h = next.(hub)
	if loads != 2 || !strings.Contains(xansi.Strip(h.View()), "✓ Use a profile: done") {
		t.Errorf("after the action: %d loads\n%s", loads, xansi.Strip(h.View()))
	}

	next, _ = h.Update(actedMsg{id: ActSignOut, err: errors.New("stopped. Nothing changed")})
	if view := xansi.Strip(next.(hub).View()); !strings.Contains(view, "Sign out: stopped. Nothing changed") {
		t.Errorf("a stopped action:\n%s", view)
	}

	for _, k := range []tea.KeyMsg{key("q"), esc} {
		if _, cmd := h.Update(k); cmd == nil || cmd() != tea.Quit() {
			t.Errorf("%s does not quit", k)
		}
	}

	// The action itself runs in this process, with the header, then enter.
	step := &inPlace{header: "This machine › Use a profile", run: func() error { return h.cfg.Do(ActUse) }, in: strings.NewReader("\n")}
	var out strings.Builder
	step.SetStdout(&out)
	if err := step.Run(); err != nil || len(ran) != 1 || !strings.Contains(xansi.Strip(out.String()), "This machine › Use a profile") ||
		!strings.Contains(out.String(), "Press enter to go back to This machine.") {
		t.Errorf("the step: %v %v %q", err, ran, out.String())
	}
}

// A tall tree is cut, never the actions.
func TestATallTreeKeepsTheActions(t *testing.T) {
	a := newAccounts(machineView, "", AccountActions(false, true), ActSignIn)
	panel := xansi.Strip(a.panel(100, 20))
	if lines := strings.Count(panel, "\n") + 1; lines > 20 || !strings.Contains(panel, "more lines: parley accounts shows them all") || !strings.Contains(panel, "Quit") {
		t.Errorf("%d lines:\n%s", lines, panel)
	}
}

// Tab 6 of parley tui: the same screen; enter runs `parley accounts guide
// <action>` with the terminal, and the tree is read again after it.
func TestTheAccountsTab(t *testing.T) {
	var asked []string
	var terminal bool
	m := model{width: 120, height: 50, run: func(id string, args, env []string, term bool) tea.Cmd {
		asked, terminal = args, term
		return func() tea.Msg { return ranMsg{id: id, args: args} }
	}}
	m.acc = newAccounts(machineView, "", AccountActions(false, false), ActSignIn)
	m = press(t, m, "6")
	view := xansi.Strip(m.View())
	for _, want := range []string{"6 ACCOUNTS", "krasaee-statefs-io", "Roster  [local]", "▸ Sign in", "enter does it, with the terminal"} {
		if !strings.Contains(view, want) {
			t.Errorf("tab 6 does not show %q:\n%s", want, view)
		}
	}

	if strings.Contains(view, "Quit") || strings.Contains(view, "Set up this machine") {
		t.Errorf("tab 6 lists the hub's own actions:\n%s", view)
	}

	next, _ := m.Update(down)
	next, cmd := next.(model).Update(enter)
	if cmd == nil || !terminal || strings.Join(asked, " ") != "accounts guide use" {
		t.Fatalf("enter ran %v (terminal %v)", asked, terminal)
	}

	next, _ = next.(model).Update(cmd())
	if view := xansi.Strip(next.(model).View()); !strings.Contains(view, "✓ Use a profile: done") {
		t.Errorf("after the guide:\n%s", view)
	}
}

// PARLEY_TUI_CAPTURE=<file> writes each screen as text, for a person to read.
func TestCaptureTheScreens(t *testing.T) {
	path := os.Getenv("PARLEY_TUI_CAPTURE")
	if path == "" {
		t.Skip("PARLEY_TUI_CAPTURE is not set")
	}

	h := hub{a: newAccounts(machineView, "4f1c9a2e-77", AccountActions(false, true), ActSignIn)}
	h.a.width, h.a.height = 120, 60
	m := model{width: 120, height: 50}
	m.acc = newAccounts(machineView, "4f1c9a2e-77", AccountActions(false, false), ActSignIn)
	m = press(t, m, "6")
	q := newChooser(whoActs())
	where := newChooser(Question{Header: "This machine › krasaee-statefs-io › where", Title: "Where is this agent used?", Default: 1, Choices: []Choice{
		{Label: "This project: ~/dev/shop", Hint: "It is used again next time"},
		{Label: "This terminal session only", Hint: "The choice ends with the session"},
		{Label: "All agents on this machine", Hint: "It becomes the default"},
	}})
	done, _ := q.key(enter)
	out := "== parley login: This machine (full screen) ==\n" + xansi.Strip(h.View()) +
		"\n\n== a question: who acts ==\n" + xansi.Strip(q.View()) +
		"\n== the same question, answered ==\n" + xansi.Strip(done.View()) +
		"\n== a question: where ==\n" + xansi.Strip(where.View()) +
		"\n== parley tui, tab 6 ==\n" + xansi.Strip(m.View()) + "\n"
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
}
