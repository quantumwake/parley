package plugin

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/store"
)

// personSeat is an agent session whose acting identity is cached as a
// person's, working in a folder called dir.
func personSeat(t *testing.T, folder, kind string) (*carryWorld, string) {
	t.Helper()
	w := newCarryWorld(t)
	cwd := filepath.Join(t.TempDir(), folder)
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}

	rememberKind(w.cur, Claims{Kind: kind})
	return w, cwd
}

func TestHandleFromFolderFollowsTheHandleRules(t *testing.T) {
	for in, want := range map[string]string{
		"statefs":                     "statefs",
		"My Project":                  "my-project",
		"__x":                         "x",
		"parley.v2":                   "parley.v2",
		"ünï":                         "n",
		"a-very-long-folder-name-123": "a-very-long-folder-n",
		"-.-":                         "agent",
	} {
		got := handleFromFolder(filepath.Join(t.TempDir(), in))
		if got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}

		if err := ValidHandle(got); err != nil {
			t.Errorf("%q gave an invalid handle %q", in, got)
		}
	}
}

// The case from the field: a person's account, an agent session, no handle.
func TestAnAgentSessionActingAsAPersonGetsAFolderHandle(t *testing.T) {
	w, cwd := personSeat(t, "statefs", "person")
	if h := ensureDefaultHandle(w.cur, cwd); h != "statefs" {
		t.Fatalf("default %q", h)
	}

	if Participant(w.cur) != "statefs" {
		t.Fatal("the handle is the session's")
	}

	// A second call is a no-op: it has a handle now.
	if h := ensureDefaultHandle(w.cur, cwd); h != "" {
		t.Fatalf("set again: %q", h)
	}

	// A chosen handle replaces it, and is no longer marked a default.
	if _, err := SetParticipant(w.cur, "reviewer"); err != nil {
		t.Fatal(err)
	}

	if markerSet(autoHandlePath(w.cur)) {
		t.Fatal("a chosen handle is still marked as a default")
	}
}

func TestOtherKindsAndSeatsKeepTodaysBehaviour(t *testing.T) {
	for _, kind := range []string{"agent", "service", "application", ""} {
		w, cwd := personSeat(t, "statefs", kind)
		if h := ensureDefaultHandle(w.cur, cwd); h != "" {
			t.Errorf("kind %q got a default handle %q", kind, h)
		}
	}

	// A session with a handle keeps it.
	w, cwd := personSeat(t, "statefs", "person")
	if _, err := SetParticipant(w.cur, "champion"); err != nil {
		t.Fatal(err)
	}

	if h := ensureDefaultHandle(w.cur, cwd); h != "" || Participant(w.cur) != "champion" {
		t.Fatalf("a chosen handle was replaced: %q", Participant(w.cur))
	}

	// A handle given to one channel counts as a choice.
	w2, cwd2 := personSeat(t, "statefs", "person")
	carryFollow(t, w2.cur, "x", w2.channel("x", 0), "full", 0)
	_ = writeJSONFile(sessionFile(w2.cur, "x"), sessionState{Joined: true, Participant: "scribe"})
	if h := ensureDefaultHandle(w2.cur, cwd2); h != "" {
		t.Fatalf("default over a per-channel handle: %q", h)
	}

	// A terminal (no session) is a viewer: nothing.
	w3, cwd3 := personSeat(t, "statefs", "person")
	w3.cur.Session = ""
	if h := ensureDefaultHandle(w3.cur, cwd3); h != "" {
		t.Fatalf("a terminal got %q", h)
	}
}

// The kind is cached for one identity in one directory only.
func TestTheKindCacheIsKeyedByTheIdentity(t *testing.T) {
	w, _ := personSeat(t, "statefs", "person")
	if cachedKind(w.cur) != "person" {
		t.Fatal("not cached")
	}

	other := w.cur
	other.Directory = "http://127.0.0.1:2"
	if cachedKind(other) != "" {
		t.Fatal("another directory read the cached kind")
	}

	f, _ := os.ReadFile(kindPath(w.cur))
	if !strings.Contains(string(f), `"person"`) {
		t.Fatal(string(f))
	}

	_ = os.Remove(kindPath(w.cur))
	if cachedKind(w.cur) != "" {
		t.Fatal("unknown kind must read as unknown")
	}
}

// A post shows the handle, and the identity and session stay beside it.
func TestAPostShowsTheDefaultHandleAndTheAccount(t *testing.T) {
	w, cwd := personSeat(t, "statefs", "person")
	t.Chdir(cwd)
	ctx := context.Background()
	if err := CreateShared(ctx, w.cur, "room", "", nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := Join(ctx, w.cur, "room", "full", "all", "", io.Discard); err != nil {
		t.Fatal(err)
	}
	id, _ := followedAs(w.cur, "room")
	if err := Post(ctx, w.cur, "room", "comment", "hello", "", "", nil, io.Discard); err != nil {
		t.Fatal(err)
	}

	fresh, _ := StoreFromEnv(w.cur)
	for e, err := range fresh.Scan(ctx, id.ID, 0, 0) {
		if err != nil {
			t.Fatal(err)
		}

		if e.Participant != "statefs" || e.Identity != "acct-krasaee-3b36f1ecf177" {
			t.Fatalf("row %q by %q", e.Participant, e.Identity)
		}

		if got := speakerOf(e); got != "statefs (acct-krasaee-3b36f1ecf177#b88576ad)" {
			t.Fatalf("shown as %q", got)
		}

		return
	}

	t.Fatal("no row")
}

// The start text says the name and how to change it.
func TestSessionStartTellsTheAgentItsDefaultName(t *testing.T) {
	w, cwd := personSeat(t, "statefs", "person")
	t.Chdir(cwd)
	got := sessionStart(context.Background(), w.cur, true)
	if !strings.Contains(got, `Your name here is "statefs"`) || !strings.Contains(got, "participant <name>") {
		t.Fatalf("start text %q", got)
	}

	if again := sessionStart(context.Background(), w.cur, true); strings.Contains(again, "Your name here is") {
		t.Fatalf("said on every start: %q", again)
	}
}

var _ store.Store // the tests share the carry world's store

// A first start with no cached kind gives no default. Once a token
// exchange has cached it, the next start gives one.
func TestTheDefaultHandleWaitsForTheKindToBeKnown(t *testing.T) {
	w, cwd := personSeat(t, "statefs", "person")
	_ = os.Remove(kindPath(w.cur))
	if h := ensureDefaultHandle(w.cur, cwd); h != "" {
		t.Fatalf("a default without a known kind: %q", h)
	}

	rememberKind(w.cur, Claims{Kind: "person"})
	if h := ensureDefaultHandle(w.cur, cwd); h != "statefs" {
		t.Fatalf("after the kind is known: %q", h)
	}
}
