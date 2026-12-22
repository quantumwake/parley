package tui

// machine.go — the ACCOUNTS screen: everything about sign-in on this machine
// as one tree (plugin.Machine), and what a person can do with it.
//
// Problem: `parley setup` said "This machine already uses the profile X. 1)
// Keep it 2) Set up another one" to a person with ten profiles, many keys and
// a roster. Nothing showed how profiles, keys, names and the live sessions
// fit together, or which of them live on this machine and which at a
// directory.
//
// Decision: one screen that `parley login`, `parley setup`, `parley accounts
// guide` and `parley tui` (tab 6) all draw. At the top the tree, the same as
// `parley accounts`: each profile with its directory, how it signs in and the
// machine default; its keys; the live sessions under the key each acts as;
// then the roster. Everything is marked local, except the directory, the one
// part that is somewhere else. Under the tree, the actions, one per line,
// with a faint hint: arrows move, enter does it, q leaves.
//
// The screen only draws and chooses. What an action does is cmd/parley's: it
// runs with the terminal (the guides ask their questions in place), and the
// screen comes back with the tree read again.

import (
	"fmt"
	"io"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/plugin"
)

// Action is one thing the screen can do.
type Action struct {
	ID    string
	Label string
	Hint  string
}

// The actions, by ID. cmd/parley runs each (accountsguide.go).
const (
	ActSetup     = "setup"
	ActSignIn    = "sign-in"
	ActUse       = "use"
	ActAgentNew  = "agent-new"
	ActAgentHave = "agent-have"
	ActLink      = "link"
	ActRoster    = "roster"
	ActSignOut   = "sign-out"
	ActQuit      = "quit"
)

// AccountActions are the actions in order. setup adds the questions of
// `parley setup` first; quit adds a line to leave (the hub has it, the tab of
// `parley tui` has q).
func AccountActions(setup, quit bool) []Action {
	var out []Action
	if setup {
		out = append(out, Action{ActSetup, "Set up this machine", "which sessions parley is on for, and add parley to the agent CLIs"})
	}

	out = append(out,
		Action{ActSignIn, "Sign in", "sign in again to a profile here, or make a new one for another directory"},
		Action{ActUse, "Use a profile", "for this machine, this project, or this terminal session"},
		Action{ActAgentNew, "Make an agent", "a new agent of yours, with its own key on this machine"},
		Action{ActAgentHave, "Use an agent you have", "one of your agents acts here"},
		Action{ActLink, "Use an enrollment link", "a link for one more key of an agent, from your directory"},
		Action{ActRoster, "Roster: add or remove a name", "the names that sessions on this machine may take"},
		Action{ActSignOut, "Sign out", "forget a sign-in that is kept on this machine"},
	)

	if quit {
		out = append(out, Action{ActQuit, "Quit", ""})
	}

	return out
}

// accounts is the screen's state.
type accounts struct {
	load    func() plugin.MachineView
	tree    plugin.MachineView
	me      string // this process's agent session, "" in a terminal
	actions []Action
	cursor  int
	flash   string
	err     string
	width   int
	height  int
}

func newAccounts(load func() plugin.MachineView, me string, actions []Action, def string) accounts {
	a := accounts{load: load, me: me, actions: actions}
	for i, act := range actions {
		if act.ID == def {
			a.cursor = i
		}
	}

	return a.reload()
}

// reload reads the tree again: an action changed it.
func (a accounts) reload() accounts {
	if a.load != nil {
		a.tree = a.load()
	}

	return a
}

// key moves, or answers the action that enter chose ("" for none).
func (a accounts) key(k tea.KeyMsg) (accounts, string) {
	switch k.String() {
	case "up", "k", "shift+tab":
		if a.cursor > 0 {
			a.cursor--
		}
	case "down", "j", "tab":
		if a.cursor+1 < len(a.actions) {
			a.cursor++
		}
	case "home", "g":
		a.cursor = 0
	case "end", "G":
		a.cursor = max(0, len(a.actions)-1)
	case "enter", " ":
		if a.cursor < len(a.actions) {
			a.flash, a.err = "", ""
			return a, a.actions[a.cursor].ID
		}
	}

	return a, ""
}

// acted is an action having ended: the tree again, and what happened.
func (a accounts) acted(label string, err error) accounts {
	a = a.reload()
	a.flash, a.err = "", ""
	if err != nil {
		a.err = label + ": " + firstLine(err.Error())
		return a
	}

	a.flash = label + ": done"
	return a
}

// label is the label of the action id.
func (a accounts) label(id string) string {
	for _, act := range a.actions {
		if act.ID == id {
			return act.Label
		}
	}

	return id
}

// panel is the screen without a status line: the tree, then the actions.
// Rows past height are cut from the tree, never from the actions.
func (a accounts) panel(width, height int) string {
	if width <= 0 {
		width = 100
	}

	acts := a.actionLines(width)
	tree := strings.Split(strings.TrimRight(MachineTree(a.tree, a.me, width), "\n"), "\n")
	if room := height - len(acts) - 2; height > 0 && len(tree) > room {
		cut := len(tree) - max(room-1, 3)
		tree = append(tree[:max(room-1, 3)], dim.Render(fmt.Sprintf("  … %d more lines: parley accounts shows them all", cut)))
	}

	return strings.Join(tree, "\n") + "\n\n" + strings.Join(acts, "\n")
}

func (a accounts) actionLines(width int) []string {
	fit := func(s string) string { return xansi.Truncate(s, width, "…") }
	out := []string{bright.Render("What do you want to do?")}
	wide := 0
	for _, act := range a.actions {
		wide = max(wide, len([]rune(act.Label)))
	}

	for i, act := range a.actions {
		mark, label := "  ", fmt.Sprintf("%-*s", wide, act.Label)
		if i == a.cursor {
			mark, label = amber.Render("▸ "), amber.Render(label)
		}

		line := "  " + mark + label
		if act.Hint != "" {
			line += "  " + dim.Render(act.Hint)
		}

		out = append(out, fit(line))
	}

	return out
}

// status is the line under the screen.
func (a accounts) status() string {
	switch {
	case a.err != "":
		return amber.Render(" " + a.err)
	case a.flash != "":
		return green.Render(" ✓ " + a.flash)
	}

	return dim.Render(" ↑/↓ move · enter do it · q quit")
}

// MachineTree draws the tree of this machine. me is this process's agent
// session, marked in the tree.
func MachineTree(m plugin.MachineView, me string, width int) string {
	if width <= 0 {
		width = 100
	}

	var b strings.Builder
	line := func(s string) { b.WriteString(xansi.Truncate(s, width, "…") + "\n") }
	local := dim.Render("[local]")
	line(bright.Render("This machine") + "  " + dim.Render("profiles, keys and names live here; each profile talks to one directory, the only part that is not here"))
	if len(m.Profiles) == 0 {
		line("  " + amber.Render("no profile yet") + dim.Render(": choose Sign in below"))
	}

	wide := 10
	for _, pv := range m.Profiles {
		wide = max(wide, len(pv.Name))
	}

	placed := map[string]bool{}
	for i, pv := range m.Profiles {
		branch, stem := "├─", "│ "
		if i == len(m.Profiles)-1 {
			branch, stem = "└─", "  "
		}

		name := fmt.Sprintf("%-*s", wide, pv.Name)
		if pv.Err != nil {
			line(branch + " " + amber.Render(name) + "  " + amber.Render("cannot be read: "+firstLine(pv.Err.Error())))
			continue
		}

		tags := []string{"agent keys"}
		if pv.Auth == "oidc" {
			tags = []string{"your sign-in"}
			if !pv.SignedIn {
				tags = append(tags, amber.Render("signed out"))
			}
		}

		if pv.Default {
			tags = append(tags, green.Render("machine default"))
		}

		line(branch + " " + bright.Render(name) + "  " + local + "  " + strings.Join(tags, dim.Render(" · ")))
		dir := hostOf(pv.Directory)
		if dir == "" {
			dir = "no directory"
		}

		org := ""
		if pv.Tenant != "" {
			org = dim.Render(" · organization " + pv.Tenant)
		}

		line(stem + "  " + dim.Render("directory ") + dir + " " + dim.Render("(remote)") + org)
		for j, iv := range pv.Identities {
			ib, sub := "├─", "│"
			if j == len(pv.Identities)-1 {
				ib, sub = "└─", " "
			}

			who := iv.Username
			if who == "" {
				who = dim.Render("-")
			}

			kind := dim.Render("key [local]")
			if pv.Auth == "oidc" {
				kind = dim.Render("sign-in, kept here")
				if !pv.SignedIn {
					kind = dim.Render("sign-in")
				}
			}

			line(fmt.Sprintf("%s  %s %-8s %s  %s", stem, ib, iv.Name, who, kind))
			for _, ls := range iv.Sessions {
				placed[ls.ID] = true
				line(fmt.Sprintf("%s  %s    %s", stem, sub, liveLine(ls, me)))
			}
		}
	}

	b.WriteString("\n")
	switch {
	case m.RosterErr != nil:
		line(bright.Render("Roster") + "  " + local)
		line("  " + amber.Render("cannot be read: "+firstLine(m.RosterErr.Error())))
	case !m.HasRoster || len(m.Roster.Participants) == 0:
		line(bright.Render("Roster") + "  " + local + "  " + dim.Render("no names yet: a session may take any name"))
	default:
		line(bright.Render("Roster") + "  " + local + "  " + dim.Render("the names sessions here may take, and who each acts as"))
		used := map[string]plugin.LiveSession{}
		for _, s := range m.Sessions {
			if s.Handle != "" {
				used[s.Handle] = s
			}
		}

		names := m.Roster.Names()
		nw := 8
		for _, n := range names {
			nw = max(nw, len(n))
		}

		for _, n := range names {
			state := green.Render("free")
			if s, ok := used[n]; ok {
				state = "used by " + s.Program + " " + short(s.ID)
				if s.ID == me {
					state += green.Render(" ← this session")
				}
			}

			line(fmt.Sprintf("  %-*s → %s  %s", nw, n, strings.Join(m.Roster.Participants[n].Identities, ", "), state))
		}
	}

	var other []plugin.LiveSession
	for _, ls := range m.Sessions {
		if !placed[ls.ID] {
			other = append(other, ls)
		}
	}

	if len(other) > 0 {
		b.WriteString("\n")
		line(bright.Render("Other live sessions") + "  " + dim.Render("what they act as is not known here"))
		for _, ls := range other {
			line("  " + liveLine(ls, me))
		}
	}

	return b.String()
}

// liveLine is one live session: its name first, then the program.
func liveLine(s plugin.LiveSession, me string) string {
	name := s.Handle
	if name == "" {
		name = amber.Render("no name")
	}

	out := green.Render("● ") + name + "  " + dim.Render(s.Program+" "+short(s.ID))
	if s.ID == me {
		out += "  " + green.Render("← this session")
	}

	return out
}

// hostOf is a directory URL without its scheme.
func hostOf(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	return strings.TrimRight(u, "/")
}

// AccountsConfig is what the full-screen guide needs from cmd/parley.
type AccountsConfig struct {
	Load    func() plugin.MachineView
	Me      string
	Actions []Action
	Default string // the action chosen before the first key
	// Do runs one action with the terminal: the screen is put away while it
	// runs, and its questions are asked in place.
	Do func(id string) error
}

// hub is the full-screen guide: the screen, on its own.
type hub struct {
	a   accounts
	cfg AccountsConfig
}

// actedMsg is an action having ended.
type actedMsg struct {
	id  string
	err error
}

func (h hub) Init() tea.Cmd { return nil }

func (h hub) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		h.a.width, h.a.height = msg.Width, msg.Height
	case actedMsg:
		h.a = h.a.acted(h.a.label(msg.id), msg.err)
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return h, tea.Quit
		case "r":
			h.a = h.a.reload()
			return h, nil
		}

		var id string
		h.a, id = h.a.key(msg)
		switch id {
		case "":
			return h, nil
		case ActQuit:
			return h, tea.Quit
		}

		step := &inPlace{header: "This machine › " + h.a.label(id), run: func() error { return h.cfg.Do(id) }}
		return h, tea.Exec(step, func(err error) tea.Msg { return actedMsg{id: id, err: err} })
	}

	return h, nil
}

func (h hub) View() string {
	width := h.a.width
	if width <= 0 {
		width = 100
	}

	rule := rule.Render(strings.Repeat("─", max(20, min(width, 120))))
	return h.a.panel(width, h.a.height-2) + "\n" + rule + "\n" + h.a.status()
}

// inPlace runs an action with the terminal, in this process: a clear screen,
// the header, the action, and enter to go back.
type inPlace struct {
	header string
	run    func() error
	in     io.Reader
	out    io.Writer
}

func (s *inPlace) SetStdin(r io.Reader)  { s.in = r }
func (s *inPlace) SetStdout(w io.Writer) { s.out = w }
func (s *inPlace) SetStderr(io.Writer)   {}

func (s *inPlace) Run() error {
	out := s.out
	if out == nil {
		out = os.Stdout
	}

	fmt.Fprint(out, "\x1b[H\x1b[2J"+crumbs(s.header)+"\n\n")
	err := s.run()
	if err != nil {
		fmt.Fprintln(out, "\n"+amber.Render(err.Error()))
	}

	fmt.Fprint(out, "\n"+dim.Render("Press enter to go back to This machine. "))
	in := s.in
	if in == nil {
		in = os.Stdin
	}

	untilEnter(in)
	return err
}

// RunAccounts opens the full-screen guide. It ends when the person quits.
func RunAccounts(cfg AccountsConfig) error {
	h := hub{a: newAccounts(cfg.Load, cfg.Me, cfg.Actions, cfg.Default), cfg: cfg}
	_, err := tea.NewProgram(h, tea.WithAltScreen()).Run()
	return err
}
