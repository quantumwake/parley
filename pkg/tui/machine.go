package tui

// machine.go — the full-screen guide of `parley login` and `parley setup`: everything about sign-in on this machine
// as one tree (plugin.Machine), and what a person can do with it.
//
// Problem: `parley setup` said "This machine already uses the profile X. 1)
// Keep it 2) Set up another one" to a person with ten profiles, many keys and
// a roster. Nothing showed how profiles, keys, names and the live sessions
// fit together, or which of them live on this machine and which at a
// directory.
//
// Decision: one screen that `parley login`, `parley setup`, `parley accounts
// guide` and and the full-screen guide all draw. At the top the tree, the same as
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
	"slices"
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

// The actions, by ID. cmd/parley runs each (accountsguide.go). The menu
// shows four: the first step, who acts, sign out, quit. The others are the
// steps inside "Who your agents act as", and `parley accounts guide <id>`
// still runs each one alone.
const (
	ActSetup     = "setup"
	ActSignIn    = "sign-in"
	ActWho       = "who"
	ActUse       = "use"
	ActAgentNew  = "agent-new"
	ActAgentHave = "agent-have"
	ActLink      = "link"
	ActRoster    = "roster"
	ActSignOut   = "sign-out"
	ActQuit      = "quit"
)

// ActionIDs are every action that `parley accounts guide <id>` runs.
func ActionIDs() []string {
	return []string{ActSetup, ActSignIn, ActWho, ActUse, ActAgentNew, ActAgentHave, ActLink, ActRoster, ActSignOut}
}

// AccountActions are the actions of the menu, for the machine m. A machine
// with no profile starts with "Set up parley here", which signs in too; a
// machine with one starts with "Sign in". quit adds a line to leave (the hub
// has it, the tab of `parley tui` has q).
//
// Problem: the menu had nine lines. "Set up this machine" and "Sign in" both
// signed in; "Use a profile", "Make an agent", "Use an agent you have" and
// "Use an enrollment link" all answered one question; the roster was a step
// that most people never need.
// Decision: one line for each question a person has. The names show in the
// tree by themselves (plugin.MachineView.Names).
func AccountActions(m plugin.MachineView, quit bool) []Action {
	first := Action{ActSignIn, "Sign in", "again, or to another directory or account"}
	if len(m.Profiles) == 0 {
		first = Action{ActSetup, "Set up parley here", "sign in, choose which sessions parley records, add it to your agent CLIs"}
	}

	out := []Action{
		first,
		{ActWho, "Who your agents act as", "new agent, one you have, your account, a link"},
		{ActSignOut, "Sign out", "forget a sign-in that is kept on this machine"},
	}

	if quit {
		out = append(out, Action{ActQuit, "Quit", ""})
	}

	return out
}

// accounts is the screen's state.
type accounts struct {
	load    func() plugin.MachineView
	menu    func(plugin.MachineView) []Action // the actions for the tree
	tree    plugin.MachineView
	me      string // this process's agent session, "" in a terminal
	actions []Action
	cursor  int
	flash   string
	err     string
	width   int
	height  int
}

// newAccounts is the screen. menu gives the actions for a tree; the cursor
// starts on def, else on the first.
func newAccounts(load func() plugin.MachineView, me string, menu func(plugin.MachineView) []Action, def string) accounts {
	a := accounts{load: load, menu: menu, me: me}.reload()
	for i, act := range a.actions {
		if act.ID == def {
			a.cursor = i
		}
	}

	return a
}

// reload reads the tree again: an action changed it. The menu follows the
// tree, and the cursor stays on its action when that is still there.
func (a accounts) reload() accounts {
	if a.load != nil {
		a.tree = a.load()
	}

	if a.menu == nil {
		return a
	}

	at := ""
	if a.cursor < len(a.actions) {
		at = a.actions[a.cursor].ID
	}

	a.actions, a.cursor = a.menu(a.tree), 0
	for i, act := range a.actions {
		if act.ID == at {
			a.cursor = i
		}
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

// panel is the screen without a status line: the tree in one box, the
// actions in another. Rows past height are cut from the tree, never from
// the actions.
func (a accounts) panel(width, height int) string {
	if width <= 0 {
		width = 100
	}

	acts := a.actionLines(boxInner(width))[1:]
	tree := strings.Split(strings.TrimRight(MachineTree(a.tree, a.me, boxInner(width)), "\n"), "\n")[1:]
	if room := height - len(acts) - 5; height > 0 && len(tree) > room {
		keep := max(room-1, 3)
		cut := len(tree) - keep
		tree = append(tree[:keep], dim.Render(fmt.Sprintf("  … %d more lines: parley accounts shows them all", cut)))
	}

	return box("This machine", "all of it is here, except the directories", strings.Join(tree, "\n"), width) + "\n" +
		box("What do you want to do?", "", strings.Join(acts, "\n"), width)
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
	line(bright.Render("This machine") + "  " + dim.Render("each profile is a folder here with one way to sign in; they are side by side, grouped by the directory and organization they sign in to"))
	if len(m.Profiles) == 0 {
		line("  " + amber.Render("no profile yet") + dim.Render(": choose Set up parley here below"))
	}

	wide := 10
	for _, pv := range m.Profiles {
		wide = max(wide, len(pv.Name))
	}

	placed := map[string]bool{}
	for _, g := range treeGroups(m.Profiles) {
		line(g.head)
		for _, pv := range g.profiles {
			name := fmt.Sprintf("%-*s", wide, pv.Name)
			if pv.Err != nil {
				line("  " + amber.Render(name) + "  " + amber.Render(firstLine(pv.Err.Error())))
				continue
			}

			kind, tags := "agent key   ", []string{}
			if pv.Auth == "oidc" {
				kind = "your sign-in"
				if !pv.SignedIn {
					tags = append(tags, amber.Render("signed out"))
				}
			}

			if len(pv.Identities) == 1 && pv.Identities[0].Username != "" {
				tags = append([]string{pv.Identities[0].Username}, tags...)
			}

			if pv.Default {
				tags = append(tags, green.Render("machine default"))
			}

			var live []plugin.LiveSession
			for _, iv := range pv.Identities {
				live = append(live, iv.Sessions...)
			}

			head := "  " + bright.Render(name) + "  " + dim.Render(kind) + "  " + strings.Join(tags, dim.Render(" · "))
			if len(pv.Identities) <= 1 && len(live) > 0 {
				if len(tags) > 0 {
					head += dim.Render(" · ")
				}

				head += liveNames(live, me, width-xansi.StringWidth(head))
			}

			line(head)
			for _, ls := range live {
				placed[ls.ID] = true
			}

			if len(pv.Identities) <= 1 {
				continue
			}

			for _, iv := range pv.Identities {
				sub := "  " + strings.Repeat(" ", wide) + "  " + dim.Render("key "+iv.Name) + "  " + iv.Username
				if len(iv.Sessions) > 0 {
					sub += dim.Render(" · ") + liveNames(iv.Sessions, me, width-xansi.StringWidth(sub)-3)
				}

				line(sub)
			}
		}
	}

	b.WriteString("\n")
	for _, l := range nameLines(m, me) {
		line(l)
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

// nameLines are the names of this machine, under a heading: each name, who
// it acts as, and the session that uses it now.
func nameLines(m plugin.MachineView, me string) []string {
	hint, rows := namesParts(m, me)
	return append([]string{bright.Render("Names") + "  " + dim.Render("[local]") + "  " + dim.Render(hint)}, rows...)
}

// namesParts are the names of this machine: a hint that says what they are,
// and a line for each name. A name shows when a session takes it; the roster
// adds the names that the user reserved.
func namesParts(m plugin.MachineView, me string) (hint string, rows []string) {
	names := m.Names()
	switch {
	case m.RosterErr != nil:
		rows = append(rows, amber.Render("  the roster cannot be read: "+firstLine(m.RosterErr.Error())))
		hint = "the names of the sessions here"
	case len(names) == 0:
		return "no session has a name yet. A name shows here when a session takes one", nil
	case m.HasRoster && len(m.Roster.Participants) > 0:
		hint = "of the sessions here; the roster reserves some"
	default:
		hint = "of the sessions here; each shows when a session takes it"
	}

	nw, aw := 8, 8
	for _, n := range names {
		nw, aw = max(nw, len(n.Name)), max(aw, len(strings.Join(n.ActsAs, ", ")))
	}

	for _, n := range names {
		acts := strings.Join(n.ActsAs, ", ")
		if acts == "" {
			acts = "-"
		}

		var state []string
		if n.Reserved {
			state = append(state, "reserved")
		}

		for _, s := range n.Live {
			st := green.Render("● ") + s.Program + " " + short(s.ID)
			if s.ID == me {
				st = green.Render("● this session")
			}

			state = append(state, st)
		}

		if len(n.Live) == 0 {
			state = append(state, green.Render("free"))
		}

		rows = append(rows, fmt.Sprintf("  %-*s  %-*s  %s", nw, n.Name, aw, acts, strings.Join(state, dim.Render(" · "))))
	}

	return hint, rows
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

// treeGroup is the profiles that sign in to one directory and organization.
type treeGroup struct {
	head     string
	profiles []plugin.ProfileView
}

// treeGroups puts the profiles under the directory and organization each
// signs in to: no profile sits under another, and profiles that share an
// organization are side by side. The group of the machine default comes
// first; in a group, a person's sign-in comes before the agent keys.
//
// Problem (the owner, 2026-12-22): a tree of one branch per profile read as
// if alethic-engineer were inside krasaee-statefs-io, or not related to it.
// They are two profiles; both sign in to the same organization.
func treeGroups(pvs []plugin.ProfileView) []treeGroup {
	key := func(pv plugin.ProfileView) string {
		switch {
		case pv.Err != nil:
			return "\xff"
		case pv.Directory == "":
			return "\xfe"
		}

		return hostOf(pv.Directory) + "\x00" + pv.Tenant
	}

	first := ""
	for _, pv := range pvs {
		if pv.Default {
			first = key(pv)
		}
	}

	byKey := map[string]*treeGroup{}
	var keys []string
	for _, pv := range pvs {
		k := key(pv)
		g := byKey[k]
		if g == nil {
			g = &treeGroup{head: groupHead(pv)}
			byKey[k] = g
			keys = append(keys, k)
		}

		g.profiles = append(g.profiles, pv)
	}

	slices.SortStableFunc(keys, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == first:
			return -1
		case b == first:
			return 1
		}

		return strings.Compare(a, b)
	})

	out := make([]treeGroup, 0, len(keys))
	for _, k := range keys {
		g := *byKey[k]
		slices.SortStableFunc(g.profiles, func(a, b plugin.ProfileView) int {
			return boolRank(a.Auth != "oidc") - boolRank(b.Auth != "oidc")
		})

		out = append(out, g)
	}

	return out
}

func boolRank(b bool) int {
	if b {
		return 1
	}

	return 0
}

// groupHead is the heading of a tree group.
func groupHead(pv plugin.ProfileView) string {
	switch {
	case pv.Err != nil:
		return amber.Render("cannot be read")
	case pv.Directory == "":
		return dim.Render("no directory set")
	}

	head := dim.Render("signs in to ") + bright.Render(hostOf(pv.Directory))
	if pv.Tenant != "" {
		head += dim.Render(" · organization ") + bright.Render(pv.Tenant)
	}

	return head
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
	Menu    func(plugin.MachineView) []Action // the actions for the tree
	Default string                            // the action chosen before the first key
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
	h := hub{a: newAccounts(cfg.Load, cfg.Me, cfg.Menu, cfg.Default), cfg: cfg}
	_, err := tea.NewProgram(h, tea.WithAltScreen()).Run()
	return err
}
