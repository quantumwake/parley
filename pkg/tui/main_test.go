package tui

import (
	"os"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// No test reads the profile that the checkout is tied to: a test asks for
// its own profile, or for none.
func TestMain(m *testing.M) {
	profile.SkipThisCheckout()
	plugin.ThisTerminal = func() (string, bool) { return "tab-1", true }
	os.Exit(m.Run())
}
