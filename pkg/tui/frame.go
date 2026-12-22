package tui

// frame.go — the tabs of `parley tui`, and the box each screen draws in.
//
// Problem: the TUI had six tabs. Three of them were about one thing, sign-in:
// PROFILES, ACCOUNT and ACCOUNTS, side by side. Each screen was lines under a
// rule, and a person could not see where one part ended and the next began.
//
// Decision (the owner, 2026-12-22): four tabs, named for what a person looks
// for: CHANNELS, ACCOUNTS, SESSIONS, SETTINGS. ACCOUNTS has all of sign-in.
// Each part of a screen is in a box with its title in the top edge.

import (
	"strings"

	xansi "github.com/charmbracelet/x/ansi"
)

// tabOrder is the screens that tab and the digits go to, in order.
var tabOrder = []view{viewList, viewIdentities, viewSeats, viewControls}

// tabNames are their names, in the same order.
var tabNames = []string{"CHANNELS", "ACCOUNTS", "SESSIONS", "SETTINGS"}

// tabOf is the tab of v: the stream is a part of CHANNELS. -1 for none.
func tabOf(v view) int {
	if v == viewStream {
		return 0
	}

	for i, t := range tabOrder {
		if t == v {
			return i
		}
	}

	return -1
}

// boxWidth is the width of a box on a screen width wide.
func boxWidth(width int) int {
	if width <= 0 {
		width = 100
	}

	return max(30, min(width, 120))
}

// boxInner is the room for text in a box on a screen width wide.
func boxInner(width int) int { return boxWidth(width) - 4 }

// box draws body in a frame with title, and a faint hint, in its top edge.
// A line too long for the box is cut, never wrapped.
func box(title, hint, body string, width int) string {
	w := boxWidth(width)
	inner := w - 4
	head := " " + bright.Render(title) + " "
	if hint != "" {
		head += dim.Render("· "+hint) + " "
	}

	if xansi.StringWidth(head) > w-3 {
		head = xansi.Truncate(head, w-4, "…") + " "
	}

	var b strings.Builder
	b.WriteString(rule.Render("╭─") + head + rule.Render(strings.Repeat("─", max(0, w-3-xansi.StringWidth(head)))+"╮") + "\n")
	for _, l := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		l = xansi.Truncate(l, inner, "…")
		b.WriteString(rule.Render("│ ") + l + strings.Repeat(" ", max(0, inner-xansi.StringWidth(l))) + rule.Render(" │") + "\n")
	}

	b.WriteString(rule.Render("╰" + strings.Repeat("─", w-2) + "╯"))
	return b.String()
}

// keyLine is the keys of a screen, each key lit: "l sign in · s sign out".
func keyLine(pairs ...[2]string) string {
	var parts []string
	for _, p := range pairs {
		parts = append(parts, amber.Render(p[0])+" "+p[1])
	}

	return strings.Join(parts, dim.Render("  ·  "))
}
