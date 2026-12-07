package tui

import (
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
)

func TestVisibleFilter(t *testing.T) {
	m := model{rows: []plugin.SharedRow{
		{Name: "cli development", Description: "cli"},
		{Name: "health reports", Description: "health"},
	}, filter: "heal"}
	got := m.visible()
	if len(got) != 1 || got[0].Name != "health reports" {
		t.Fatalf("%+v", got)
	}
}
