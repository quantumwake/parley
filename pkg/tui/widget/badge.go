package widget

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Badge is a post's kind as one short label: REQUEST, CLAIM, MOVE → build,
// CLOSE · resolved, QUESTION, ANSWER, REPORT, STATUS. A plain comment has
// none: it is the default, and a badge on every post would say nothing.
// Without colour the label is bracketed, so it still stands apart.
func Badge(kind, stage, outcome string, t Theme) string {
	label := badgeLabel(kind, stage, outcome)
	if label == "" {
		return ""
	}

	if !t.Color {
		return "[" + label + "]"
	}

	return lipgloss.NewStyle().
		Foreground(lipgloss.Color("16")).
		Background(lipgloss.Color(badgeColour(kind, outcome))).
		Bold(true).
		Render(" " + label + " ")
}

// badgeLabel is the badge's words.
func badgeLabel(kind, stage, outcome string) string {
	kind = strings.TrimPrefix(kind, "post.")
	switch kind {
	case "", "comment":
		return ""
	case "move":
		if stage == "" {
			return "MOVE"
		}

		return "MOVE → " + stage
	case "close":
		if outcome == "" {
			return "CLOSE"
		}

		return "CLOSE · " + outcome
	case "request", "claim":
		if stage == "" {
			return strings.ToUpper(kind)
		}

		return strings.ToUpper(kind) + " · " + stage
	}

	return strings.ToUpper(kind)
}

// badgeColour is the badge's background: work in the warm colours, an
// exchange in the cool ones, reports and statuses grey. A close says how
// it ended: green resolved, amber handed over, red dropped.
func badgeColour(kind, outcome string) string {
	switch strings.TrimPrefix(kind, "post.") {
	case "request":
		return "214"
	case "claim":
		return "42"
	case "move":
		return "81"
	case "close":
		return closeColour(outcome)
	case "question", "ask_approval", "ask_merge", "ask_release", "ask_delete":
		return "176"
	case "answer", "decision":
		return "75"
	}

	return "248"
}

func closeColour(outcome string) string {
	switch outcome {
	case "resolved":
		return "42"
	case "dropped":
		return "203"
	}

	return "214"
}
