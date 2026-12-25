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
	for _, k := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "KAS_SESSION_ID", "ANTIGRAVITY_SOURCE_METADATA"} {
		_ = os.Unsetenv(k) // the tests may run in an agent session
	}

	plugin.ThisTerminal = func() (string, bool) { return "tab-1", true }
	os.Exit(m.Run())
}
