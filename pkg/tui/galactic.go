package tui

// galactic.go is Galactic mode: the same screens with everything showing.
// ctrl+g switches it on every screen but the composer, and it stays until
// switched again.
//
// Off, the TUI shows what most people need. On, it adds: every command in
// the search with its help, the files and settings of the row under the
// cursor, and the extra keys of each screen. It never changes what a key
// does, so nothing learned in one mode is wrong in the other.

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// galacticFile is there when the mode is on.
func galacticFile() string { return filepath.Join(profile.Home(), "tui-galactic") }

func galacticOn() bool {
	_, err := os.Stat(galacticFile())
	return err == nil
}

// toggleGalactic switches the mode and keeps the choice. A choice that
// cannot be kept still holds for this run.
func (m model) toggleGalactic() model {
	m.galactic = !m.galactic
	var err error
	if m.galactic {
		if err = os.MkdirAll(profile.Home(), 0o700); err == nil {
			err = os.WriteFile(galacticFile(), nil, 0o600)
		}
	} else if err = os.Remove(galacticFile()); os.IsNotExist(err) {
		err = nil
	}

	m.flash = "Galactic mode is off"
	if m.galactic {
		m.flash = "Galactic mode: every command, every detail"
	}

	if err != nil {
		m.flash += " (for this run only: " + err.Error() + ")"
	}

	return m
}

// field is one line of a detail block.
type detailLine struct{ key, value string }

func detailBlock(title string, width int, lines []detailLine) string {
	var b strings.Builder
	b.WriteString("\n" + rule.Render(strings.Repeat("─", max(20, min(width, 110)))) + "\n")
	b.WriteString("  " + amber.Render("✦ "+title) + "\n")
	for _, l := range lines {
		if l.value != "" {
			b.WriteString("  " + cell(dim, l.key, 14) + cellPlain(clean(oneLine(l.value)), max(width-18, 20)) + "\n")
		}
	}

	return b.String()
}

// channelDetail is the channel under the cursor, whole.
func channelDetail(r plugin.SharedRow, width int) string {
	return detailBlock(r.Name, width, []detailLine{
		{"id", r.ID}, {"access", r.Access}, {"joined", r.Subscribed}, {"labels", r.Tags}, {"about", r.Description},
	})
}

// profileDetail is a profile's settings and files.
func profileDetail(r idRow, base plugin.Env, width int) string {
	if r.Profile == profile.Legacy {
		return detailBlock(r.Profile, width, []detailLine{{"what", "the layout from before profiles (~/.statefs-ai, ~/.statefs)"}})
	}

	f, paths, err := profile.Load(r.Profile)
	if err != nil {
		return detailBlock(r.Profile, width, []detailLine{{"problem", err.Error()}})
	}

	ai, chosen := "off", ""
	if f.StatefsAI != nil {
		ai = f.StatefsAI.API
	}

	if r.Here {
		chosen = base.Profile.ChosenBy()
	}

	lines := []detailLine{
		{"directory", f.Directory}, {"organization", f.Tenant}, {"sign-in", r.Auth}, {"issuer", f.Auth.Issuer},
		{"network", f.Network.Scope}, {"statefs.ai", ai}, {"file", paths.Config}, {"chosen by", chosen},
	}
	if r.id != nil {
		lines = append(lines, detailLine{"key file", r.id.Path})
	}

	return detailBlock(r.Profile, width, lines)
}
