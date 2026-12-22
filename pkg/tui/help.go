package tui

// help.go — ? shows every key, for the screen in front first. Any key
// closes it. It is the key map in one place; the status bar shows only
// the keys of the moment.

import (
	"strings"

	xansi "github.com/charmbracelet/x/ansi"
)

// helpSection is one block of the help: a title and its keys.
type helpSection struct {
	title string
	keys  [][2]string
}

var (
	helpGlobal = helpSection{"everywhere", [][2]string{
		{"tab · 1-6", "next screen · go to a screen"},
		{":", "search and run any parley command; tab completes it"},
		{"ctrl+g", "Galactic mode: every command and every detail, or back"},
		{"j/k · ↓/↑", "move"},
		{"r", "refresh"},
		{"?", "this help (any key closes it)"},
		{"q · ctrl+c", "back from a conversation · quit"},
	}}
	helpSeats    = helpSection{"1 SEATS", [][2]string{{"", "who is on this machine and what each is doing; nothing to change here"}}}
	helpControls = helpSection{"2 CONTROLS", [][2]string{{"e", "edit the handle (enter sets, esc cancels)"}, {"space", "turn the feature under the cursor on or off for this machine"}, {"p", "turn it on or off for this project (.parley-features); not for a machine-only feature"}}}
	helpChannels = helpSection{"3 CHANNELS", [][2]string{
		{"enter", "open the conversation"},
		{"/", "filter by name or description (enter or esc ends)"},
		{"+ · -", "join · leave the conversation under the cursor"},
	}}
	helpIdentities = helpSection{"4 PROFILES", [][2]string{
		{"n", "make a new profile, step by step"},
		{"enter", "open a profile, or see the channels a key sees (in this TUI only)"},
		{"l", "sign in to the profile: a browser, or an enrollment URL"},
		{"u · p", "use it for this machine · for this project"},
		{"x", "put it aside (asks first; its files are kept)"},
	}}
	helpAccount = helpSection{"5 ACCOUNT", [][2]string{
		{"l", "sign in (oidc): the address and code to approve; esc cancels"},
		{"x", "sign out (asks first)"},
		{"o", "organizations; enter uses one, esc closes"},
	}}
	helpMachine = helpSection{"6 ACCOUNTS", [][2]string{
		{"", "this machine as one tree: profiles, their keys, the live sessions, the roster"},
		{"↑/↓ · enter", "choose an action; its guide asks with the terminal, then the tree comes back"},
		{"r", "read the tree again"},
	}}
	helpStream = helpSection{"a conversation", [][2]string{
		{"j/k", "previous · next post"},
		{"enter · space", "expand or fold a long post"},
		{"pgup/pgdn · ctrl+u/d", "scroll half a page"},
		{"g · G", "first post · last post (and follow new ones)"},
		{"c", "write a post"},
		{"R", "reply to the post under the cursor"},
		{"esc · q", "back to the channels"},
	}}
	helpComposer = helpSection{"writing a post", [][2]string{
		{"enter", "new line (the body is markdown)"},
		{"ctrl+s", "send"},
		{"ctrl+t", "next kind: comment, question, answer, report, status, request, claim, move, close"},
		{"tab · shift+tab", "next · previous field (stage, subject, evidence)"},
		{"ctrl+o", "next outcome of a close: resolved, handed_over, dropped"},
		{"ctrl+x", "not a reply after all"},
		{"esc", "hide the composer; the draft is kept for this conversation"},
	}}
)

// helpSections is the help in order: the screen in front first.
func (m model) helpSections() []helpSection {
	first := map[view][]helpSection{
		viewSeats:      {helpSeats},
		viewControls:   {helpControls},
		viewList:       {helpChannels},
		viewIdentities: {helpIdentities},
		viewAccount:    {helpAccount},
		viewMachine:    {helpMachine},
		viewStream:     {helpStream, helpComposer},
	}[m.view]

	all := append([]helpSection(nil), first...)
	all = append(all, helpGlobal)
	for _, s := range []helpSection{helpChannels, helpStream, helpComposer, helpAccount, helpMachine, helpControls, helpIdentities} {
		if !containsSection(all, s.title) {
			all = append(all, s)
		}
	}

	return all
}

func containsSection(list []helpSection, title string) bool {
	for _, s := range list {
		if s.title == title {
			return true
		}
	}

	return false
}

// helpView draws the help, cut to the rows there are.
func (m model) helpView(width int) string {
	var lines []string
	lines = append(lines, bright.Render("KEYS")+dim.Render("  any key closes this"))
	for _, s := range m.helpSections() {
		lines = append(lines, "", amber.Render("  "+s.title))
		for _, k := range s.keys {
			lines = append(lines, xansi.Truncate("    "+cellPlain(k[0], 22)+dim.Render(k[1]), width, "…"))
		}
	}

	room := max(m.height-5, 10)
	if len(lines) > room {
		lines = append(lines[:room-1], dim.Render("  … (a taller terminal shows the rest)"))
	}

	return strings.Join(lines, "\n")
}
