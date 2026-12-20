package main

import (
	"github.com/quantumwake/parley/pkg/tui"
)

// tuiSetup is what the TUI's new-profile questions need: the checks of
// `parley setup` (guide.go), so both refuse the same answers.
func tuiSetup() tui.Setup {
	return tui.Setup{
		Directory:      defaultDirectory,
		CheckDirectory: checkDirectory,
		CheckEnrollURL: checkEnrollURL,
		CheckAgentName: checkAgentName,
		Name:           freeProfileName,
		Have: func(directory, auth string) string {
			if name, exists := profileFor(directory, auth); exists {
				return name
			}

			return ""
		},
		Help: helpLines,
	}
}
