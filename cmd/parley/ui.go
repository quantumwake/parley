package main

// ui.go holds what the commands share for their human output
// (internal/termui). Each command prints its plain form, unchanged from
// before termui, unless the Printer is styled (stdout is a terminal).

import (
	"github.com/quantumwake/parley/internal/termui"
)

// newPrinter is the Printer for a command's output. Tests replace it to
// see the styled form without a terminal.
var newPrinter = termui.New

// scopeStep is the next step that tells a person parley can be kept to
// chosen projects (scope.go).
func scopeStep() termui.Step {
	return termui.S("parley scope", "is parley on here; `parley scope off` keeps it to projects you turn on")
}
