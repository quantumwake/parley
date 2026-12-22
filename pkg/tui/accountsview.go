package tui

// accountsview.go — tab 6 of `parley tui`: the ACCOUNTS screen (machine.go).
//
// Decision: the same screen as the full-screen guide of `parley login`. An
// action runs `parley accounts guide <action>` as a child with the terminal,
// as every command of the TUI that asks questions does (run.go): one
// implementation of each guide, under its own checks. The tree is read again
// when the child ends.

import (
	tea "github.com/charmbracelet/bubbletea"

	"github.com/quantumwake/parley/pkg/plugin"
)

// accountsID marks the runs of the ACCOUNTS screen.
const accountsID = "accounts"

// openMachine puts the ACCOUNTS screen in front, with the tree read again.
func (m model) openMachine() model {
	m.view, m.cursor, m.flash, m.err = viewMachine, 0, "", ""
	if m.acc.load == nil {
		m.acc = newAccounts(plugin.Machine, plugin.AgentSessionFromEnv(), tabActions, "")
		return m
	}

	m.acc = m.acc.reload()
	return m
}

// machineKey is a key on the ACCOUNTS screen; ok says it was taken.
func (m model) machineKey(k tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	switch k.String() {
	case "r":
		m.acc = m.acc.reload()
		return m, nil, true
	case "up", "k", "down", "j", "home", "g", "end", "G", "shift+tab":
		m.acc, _ = m.acc.key(k)
		return m, nil, true
	case "enter", " ":
		var id string
		m.acc, id = m.acc.key(k)
		if id == "" || id == ActQuit {
			return m, nil, true
		}

		m.flash, m.err = "", ""
		return m, m.runner()(accountsID, []string{"accounts", "guide", id}, nil, true), true
	}

	return m, nil, false
}

// accountsRan is a guide having ended: the tree again, and what happened.
func (m model) accountsRan(msg ranMsg) (tea.Model, tea.Cmd) {
	id := ""
	if len(msg.args) > 2 {
		id = msg.args[2]
	}

	m.acc = m.acc.acted(m.acc.label(id), msg.err)
	m.flash, m.err = m.acc.flash, m.acc.err
	return m, nil
}

// tabActions are the actions of tab 6: the menu, without Quit (q leaves).
func tabActions(m plugin.MachineView) []Action { return AccountActions(m, false) }
