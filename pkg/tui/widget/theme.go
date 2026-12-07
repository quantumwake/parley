package widget

import (
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// Theme is how the widgets colour what they draw.
type Theme struct {
	Color bool // false under NO_COLOR or on a terminal without colour: plain text, brackets for badges
	Dark  bool // the terminal's background is dark
}

// DetectTheme reads the terminal: NO_COLOR (through lipgloss's profile,
// which honours it) and the background. Call it before a bubbletea
// program starts: asking the terminal its background reads stdin, which
// the program owns once it runs.
func DetectTheme() Theme {
	return Theme{
		Color: lipgloss.ColorProfile() != termenv.Ascii,
		Dark:  lipgloss.HasDarkBackground(),
	}
}

// pick is the dark colour on a dark background, the light one otherwise.
func (t Theme) pick(dark, light string) lipgloss.Color {
	if t.Dark {
		return lipgloss.Color(dark)
	}

	return lipgloss.Color(light)
}

// fg is a foreground style in this theme; no style at all without colour.
func (t Theme) fg(dark, light string) lipgloss.Style {
	if !t.Color {
		return lipgloss.NewStyle()
	}

	return lipgloss.NewStyle().Foreground(t.pick(dark, light))
}

// Dim is the style for what is secondary: times, ids, hints.
func (t Theme) Dim() lipgloss.Style { return t.fg("244", "245") }

// Accent is the style for what is live or selected (parley's amber).
func (t Theme) Accent() lipgloss.Style { return t.fg("214", "166") }

// Strong is the style for names.
func (t Theme) Strong() lipgloss.Style {
	if !t.Color {
		return lipgloss.NewStyle()
	}

	return t.fg("231", "16").Bold(true)
}
