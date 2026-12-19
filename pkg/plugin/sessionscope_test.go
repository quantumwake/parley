package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/scope"
)

// One session is on where the machine is off, and only that one. Nothing
// from before the switch is recorded.
func TestASessionRuleTurnsParleyOnForThatSessionOnly(t *testing.T) {
	realScope(t)
	if _, err := scope.SetMachine(false); err != nil {
		t.Fatal(err)
	}

	dir, now := t.TempDir(), time.UnixMilli(1_800_000_000_000)
	env := Env{DataDir: t.TempDir(), Session: "s-on"}
	if changed, err := SetSessionScope(env, dir, true, now); err != nil || !changed {
		t.Fatalf("changed %v, err %v", changed, err)
	}

	if !ScopeAt("s-on", dir).On || ScopeAt("s-other", dir).On || ScopeAt("", dir).On {
		t.Fatal("the rule is for the one session")
	}

	r := readRecording(recordingPath(env))
	if !r.Recording() || !r.offAt(now.UnixMilli()-1) || !r.offAt(1) || r.offAt(now.UnixMilli()) {
		t.Fatalf("recorded from the switch on, and nothing before: %+v", r)
	}
}

// The hook of a session that is off answers the empty result and writes
// nothing, also where its project and the machine are on.
func TestASessionRuleTurnsTheHooksOff(t *testing.T) {
	realScope(t)
	env := Env{DataDir: t.TempDir(), Session: "s-off"}
	dir, now := t.TempDir(), time.Now()
	if _, _, err := scope.SetProject(dir, true); err != nil {
		t.Fatal(err)
	}

	if _, err := SetSessionScope(env, dir, false, now); err != nil {
		t.Fatal(err)
	}

	if r := readRecording(recordingPath(env)); r.Recording() {
		t.Fatal("a capture daemon that runs already must stop recording too")
	}

	in, _ := json.Marshal(map[string]any{"session_id": "s-off", "cwd": dir, "hook_event_name": "UserPromptSubmit", "prompt": "hi"})
	var out bytes.Buffer
	if err := Handle(context.Background(), env, bytes.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}

	if markerSet(SpoolDir(env)) {
		t.Fatal("the hook wrote a spool row")
	}

	// Without the rule the project decides again, from now on.
	later := now.Add(time.Hour)
	if removed, err := ClearSessionScope(env, dir, later); err != nil || !removed {
		t.Fatalf("removed %v, err %v", removed, err)
	}

	r := readRecording(recordingPath(env))
	if !ScopeAt("s-off", dir).On || !r.Recording() || !r.offAt(later.UnixMilli()-1) {
		t.Fatalf("after clear: on %v, %+v", ScopeAt("s-off", dir).On, r)
	}

	if removed, err := ClearSessionScope(env, dir, later); err != nil || removed {
		t.Fatalf("nothing to clear: removed %v, err %v", removed, err)
	}
}

// On in a session that is on already leaves its earlier part recorded.
func TestASessionRuleKeepsWhatWasRecorded(t *testing.T) {
	realScope(t)
	env, now := Env{DataDir: t.TempDir(), Session: "s-1"}, time.Now()
	if _, err := SetSessionScope(env, t.TempDir(), true, now); err != nil {
		t.Fatal(err)
	}

	if r := readRecording(recordingPath(env)); r.offAt(now.UnixMilli() - 1) {
		t.Fatalf("the earlier part was on: %+v", r)
	}
}

func TestASessionRuleNeedsASession(t *testing.T) {
	realScope(t)
	if _, err := SetSessionScope(Env{DataDir: t.TempDir()}, t.TempDir(), true, time.Now()); err == nil {
		t.Fatal("no session, no error")
	}

	if _, _, err := scope.SetSession("../x", true); err == nil {
		t.Fatal("an id that is a path was taken")
	}
}

// An id that cannot name a rule file is refused before anything is written.
func TestASessionRuleWithABadIDLeavesNoFile(t *testing.T) {
	realScope(t)
	for _, id := range []string{"a/b", "..", "../x"} {
		env := Env{DataDir: t.TempDir(), Session: id}
		for _, on := range []bool{true, false} {
			if _, err := SetSessionScope(env, t.TempDir(), on, time.Now()); !errors.Is(err, scope.ErrNoSession) {
				t.Errorf("%q, on %v: err = %v", id, on, err)
			}
		}

		if _, err := ClearSessionScope(env, t.TempDir(), time.Now()); !errors.Is(err, scope.ErrNoSession) {
			t.Errorf("%q, clear: err = %v", id, err)
		}

		left, err := os.ReadDir(env.DataDir)
		if err != nil || len(left) != 0 {
			t.Errorf("%q left %v, err %v", id, left, err)
		}
	}
}
