package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/profile"
)

// F5 again: the request was written with no name (a person's terminal).
func TestRVB_F5_RequestWithNoName(t *testing.T) {
	for _, c := range []struct{ sn, pt string }{{"s-term", ""}, {"", ""}, {"", "lead"}} {
		l := newWorkLog()
		l.Apply(event.Event{ID: "r", Kind: event.KindPostRequest, Identity: "person", SessionID: c.sn, Participant: c.pt, Content: []byte(`{"text":"Fix login"}`)}, 0)
		l.Apply(event.Event{ID: "c", Kind: event.KindPostClaim, Identity: "bot", SessionID: "s-plumb", Participant: "plumb", ParentID: "r", Content: []byte(`{"text":"mine"}`)}, 1)
		if err := checkWork(l, event.KindPostClose, "bot", "s-cove", "cove", "c", OutcomeResolved, "", "", "", moveGate{}); err == nil {
			t.Fatal("the close of the claim was not refused")
		}
		if err := checkWork(l, event.KindPostClose, "bot", "s-cove", "cove", "r", OutcomeResolved, "", "", "", moveGate{}); err == nil {
			t.Errorf("request by session %q name %q: cove closed plumb's claimed work through the request", c.sn, c.pt)
		}
	}
}

// F5 again: the request was folded into the cache by an older parley (no by_participant).
func TestRVB_F5_OldCache(t *testing.T) {
	env := Env{DataDir: t.TempDir()}
	l := newWorkLog()
	l.Apply(event.Event{ID: "r", Kind: event.KindPostRequest, Identity: "person", SessionID: "s-req", Participant: "lead", Content: []byte(`{"text":"Fix login"}`)}, 0)
	l.Next = 1
	saveWorkCache(env, "conv", l)
	b, _ := os.ReadFile(workCachePath(env, "conv"))
	if !strings.Contains(string(b), `"by_participant"`) {
		t.Fatalf("cache: %s", b)
	}
	// what 0.9.2 (same fold version) wrote: no by_participant
	old := strings.NewReplacer(`"by_participant":"lead",`, "", `"by_participant": "lead",`, "").Replace(string(b))
	if strings.Contains(old, "by_participant") {
		t.Fatalf("not stripped: %s", old)
	}
	os.WriteFile(workCachePath(env, "conv"), []byte(old), 0o600)
	l2, why := loadWorkCacheWhy(env, "conv")
	if why != "" {
		t.Fatalf("the old cache was not used: %s", why)
	}
	l2.Apply(event.Event{ID: "c", Kind: event.KindPostClaim, Identity: "bot", SessionID: "s-plumb", Participant: "plumb", ParentID: "r", Content: []byte(`{"text":"mine"}`)}, 1)
	if err := checkWork(l2, event.KindPostClose, "bot", "s-cove", "cove", "r", OutcomeResolved, "", "", "", moveGate{}); err == nil {
		t.Errorf("a request folded before the upgrade: cove closed plumb's claimed work through the request")
	}
}

// F8 again: the texts for a session with no name, with an empty roster.
func TestRVB_F8_EmptyRosterTexts(t *testing.T) {
	a, _, _ := rosterWorld(t)
	rvAgentHost(t)
	if err := SaveRoster(Roster{}); err != nil {
		t.Fatal(err)
	}
	if s := rosterLine(a, "parley"); strings.Contains(s, "from the roster") || strings.Contains(s, "Free names: none") {
		t.Errorf("session start with an empty roster: %s", s)
	}
	if err := needName(a, ""); err == nil || strings.Contains(err.Error(), "Free names in the roster: none") {
		t.Errorf("refusal with an empty roster: %v", err)
	}
}

// F2 again, legacy layout, a folder named "default" in the working directory.
func TestRVB_F2_LegacyWithADefaultFolder(t *testing.T) {
	rvNoDaemon(t)
	profileWorld(t)
	writeLegacyConfig(t, Config{Directory: "http://127.0.0.1:1"})
	if err := os.MkdirAll(filepath.Dir(EnvFromProcess().IdentityPath), 0o700); err != nil {
		t.Fatal(err)
	}
	writeIdentity(t, EnvFromProcess().IdentityPath, "legacy-agent", "http://127.0.0.1:1")
	writeIdentity(t, filepath.Join(legacyIdentitiesRoot(), "rev", "identity"), "legacy-rev", "http://127.0.0.1:1")
	project, _ := filepath.EvalSymlinks(t.TempDir())
	t.Chdir(project)
	if os.Getenv("RVB_DEFAULT_DIR") != "0" {
		os.Mkdir(filepath.Join(project, "default"), 0o755)
	}
	if authorOf(EnvFromProcess()) != "legacy-agent" {
		t.Skipf("world acts as %q at %s", authorOf(EnvFromProcess()), EnvFromProcess().IdentityPath)
	}
	hook := func(ev string) Output {
		env := EnvFromProcess()
		env.Self = "/usr/bin/true"
		return run(t, env, map[string]any{"hook_event_name": ev, "session_id": rosterSID, "cwd": project, "prompt": "go"})
	}
	hook("SessionStart")
	if err := os.WriteFile(filepath.Join(project, projectIdentityFile), []byte("rev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hook("PostToolUse")
	got := hook("UserPromptSubmit")
	if strings.Contains(got.AdditionalContext, "now acts as") {
		t.Errorf("the pin changed the session: %s", got.AdditionalContext)
	}
	e := EnvFromProcess()
	e.Session = rosterSID
	if who := authorOf(e.ResolveActing(rosterSID, project)); who != "legacy-agent" {
		t.Errorf("after the pin appeared the session acts as %s", who)
	}
	_ = profile.Legacy
}
