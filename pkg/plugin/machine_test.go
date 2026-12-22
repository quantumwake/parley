package plugin

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/quantumwake/parley/pkg/profile"
)

// The tree puts each live session under the key it acts as: by its record
// when it has one, else by its pins and its folder.
func TestTheTreeOfThisMachine(t *testing.T) {
	a, b, project := rosterWorld(t)
	b.IdentityPath = filepath.Join(profile.PathsFor("b").Identities, "reviewer", "identity")
	writeActing("s-reviewer", recordOf(b, "the roster"))

	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, profile.ProjectFile), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runningSessions = func() []RunningSession {
		return []RunningSession{
			{ID: "s-reviewer", Program: "Claude Code", Handle: "cove"},
			{ID: "s-folder", Program: "Grok", Dir: other, Handle: "plumb"},
			{ID: "s-default", Program: "Codex", Dir: project},
		}
	}

	r := Roster{Version: rosterVersion, Participants: map[string]RosterEntry{"cove": {Identities: []string{"b/reviewer"}}}}
	if err := SaveRoster(r); err != nil {
		t.Fatal(err)
	}

	m := Machine()
	if m.Default != "a" || len(m.Profiles) != 2 || m.Profiles[0].Name != "a" || !m.Profiles[0].Default {
		t.Fatalf("the profiles: %+v", m.Profiles)
	}

	if !m.HasRoster || m.RosterErr != nil || len(m.Roster.Participants) != 1 {
		t.Errorf("the roster: %+v %v", m.Roster, m.RosterErr)
	}

	where := map[string]string{}
	for _, pv := range m.Profiles {
		if pv.Auth != "keypair" || pv.Err != nil {
			t.Errorf("%s: %+v", pv.Name, pv)
		}

		for _, iv := range pv.Identities {
			for _, s := range iv.Sessions {
				where[s.ID] = iv.Ref + " " + iv.Name + " " + iv.Username
			}
		}
	}

	want := map[string]string{
		"s-reviewer": "b/reviewer reviewer agent-b-reviewer",
		"s-folder":   "b default agent-b",
		"s-default":  "a default agent-a",
	}

	for id, w := range want {
		if where[id] != w {
			t.Errorf("%s is under %q, want %q", id, where[id], w)
		}
	}

	_ = a
}

// A profile that cannot be read is in the tree, with its error.
func TestABrokenProfileIsInTheTree(t *testing.T) {
	rosterWorld(t)
	if err := os.WriteFile(profile.PathsFor("b").Config, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, pv := range Machine().Profiles {
		if pv.Name == "b" && pv.Err == nil {
			t.Errorf("b: %+v", pv)
		}
	}
}
