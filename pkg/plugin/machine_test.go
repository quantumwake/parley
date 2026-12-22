package plugin

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// The names of a machine: a roster name and a live session's name that differ
// only in case are one name, reserved, with the roster's identities; a name
// that only a session uses shows what that session acts as; no name, no line.
func TestMachineNamesMatchWithoutCase(t *testing.T) {
	m := MachineView{
		Roster:    Roster{Version: rosterVersion, Participants: map[string]RosterEntry{"Reviewer": {Identities: []string{"work/ci"}}}},
		HasRoster: true,
		Sessions: []LiveSession{
			{RunningSession: RunningSession{ID: "a", Handle: "reviewer"}, Ref: "home"},
			{RunningSession: RunningSession{ID: "b", Handle: "builder"}, Ref: "work"},
			{RunningSession: RunningSession{ID: "c", Handle: "Builder"}, Ref: "work/ci"},
			{RunningSession: RunningSession{ID: "d"}},
		},
	}

	got := m.Names()
	if len(got) != 2 {
		t.Fatalf("names: %+v", got)
	}

	b, r := got[0], got[1]
	if b.Name != "builder" || b.Reserved || len(b.Live) != 2 || strings.Join(b.ActsAs, ",") != "work,work/ci" {
		t.Errorf("builder: %+v", b)
	}

	if r.Name != "Reviewer" || !r.Reserved || len(r.Live) != 1 || r.Live[0].ID != "a" || strings.Join(r.ActsAs, ",") != "work/ci" {
		t.Errorf("Reviewer: %+v", r)
	}

	m.RosterErr = errors.New("broken")
	if got := m.Names(); len(got) != 2 || got[1].Reserved {
		t.Errorf("a roster that cannot be read reserves nothing: %+v", got)
	}
}
