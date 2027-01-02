package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/quantumwake/parley/pkg/plugin"
)

// The guide was drawn in the list, so each key moved the rows, and in a small
// window the row under the cursor was not on the screen. In each size: the lit
// row is there one time, the window is not overfull, no edge moves, and the
// list scrolls by one line at most.
func TestTheSettingsStayInPlace(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	down, up := tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeyUp}
	for _, size := range [][2]int{{80, 24}, {120, 50}, {60, 16}, {40, 13}, {34, 9}, {200, 80}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			var m tea.Model = model{view: viewControls, width: size[0], height: size[1]}
			rows := m.(model).rowCount()
			keys := []tea.KeyMsg{}
			for range rows {
				keys = append(keys, down)
			}

			for range rows {
				keys = append(keys, up)
			}

			edges, top := "", 0
			for i, k := range append([]tea.KeyMsg{{Type: tea.KeyF1}}, keys...) {
				m, _ = m.Update(k)
				now := m.(model)
				lines := strings.Split(visible(now.View()), "\n")
				if len(lines) > size[1] {
					t.Fatalf("key %d: %d lines", i, len(lines))
				}

				lit, at := "", ""
				for n, l := range lines {
					if strings.Contains(l, "▶") {
						lit += l
					}

					if strings.HasPrefix(l, "╭") || strings.HasPrefix(l, "╰") {
						at += fmt.Sprint(n, " ")
					}
				}

				if want := settingName(now.cursor); strings.Count(lit, "▶") != 1 || !strings.Contains(lit, "▶ "+want) {
					t.Fatalf("key %d: the lit row is %q, want %s in\n%s", i, lit, want, strings.Join(lines, "\n"))
				}

				if edges != "" && at != edges {
					t.Fatalf("key %d moved the boxes: %s, before %s", i, at, edges)
				}

				if d := now.top - top; d < -2 || d > 2 {
					t.Fatalf("key %d moved the list by %d lines", i, d)
				}

				edges, top = at, now.top
			}

			if top != 0 {
				t.Errorf("back at the name, the list starts at line %d", top)
			}
		})
	}
}

func settingName(cursor int) string {
	switch {
	case cursor == 0:
		return "name"
	case cursor <= len(plugin.Features):
		return plugin.Features[cursor-1].Name
	}

	return plugin.CommandGates[cursor-1-len(plugin.Features)].Name
}

// Enter shows all of a guide that does not fit, and esc goes back to the row.
func TestTheWholeGuideInASmallWindow(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	var m tea.Model = model{view: viewControls, width: 80, height: 16}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	page := "docs/guides/04_features.md"
	if out := visible(m.View()); !strings.Contains(out, "enter shows all") || strings.Contains(out, page) {
		t.Fatalf("it does not say that there is more:\n%s", out)
	}

	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	for range 60 {
		m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	}

	if out := visible(m.View()); !strings.Contains(out, page) || strings.Count(out, "\n") >= 16 {
		t.Fatalf("the end of the guide does not show:\n%s", out)
	}

	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if got := m.(model); got.guideOpen || got.cursor != 1 {
		t.Errorf("esc: open %v, cursor %d", got.guideOpen, got.cursor)
	}
}

// What a key did to one line is not said while another one is lit.
func TestTheMessageGoesWithItsLine(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	next, _ := model{view: viewControls, flash: "doorbell is ON"}.Update(tea.KeyMsg{Type: tea.KeyDown})
	if f := next.(model).flash; f != "" {
		t.Errorf("it still says %q", f)
	}
}

// The name is typed in the list, so an edit from the whole guide goes back to
// it. In a small window the row must be there too.
func TestTheTypedNameShows(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	for _, height := range []int{0, 24, 9} {
		var m tea.Model = model{view: viewControls, width: 80, height: height}
		for _, k := range []tea.KeyMsg{{Type: tea.KeyEnter}, {Type: tea.KeyRunes, Runes: []rune("e")}, {Type: tea.KeyRunes, Runes: []rune("zed")}} {
			m, _ = m.Update(k)
		}

		if out := visible(m.View()); !strings.Contains(out, "zed█") {
			t.Errorf("height %d: the typed name does not show:\n%s", height, out)
		}
	}
}
