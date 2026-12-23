package plugin

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// No name, no post, for a person's sign-in too: the folder no longer gives
// one. With a name, the post shows it beside the account.
func TestAPersonsSessionPostsWithAName(t *testing.T) {
	w, cwd := personSeat(t, "statefs", "person")
	t.Chdir(cwd)
	prev := agentHost
	t.Cleanup(func() { agentHost = prev })
	agentHost = func() string { return "claude-code" }
	ctx := context.Background()
	if err := CreateShared(ctx, w.cur, "room", "", nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := Join(ctx, w.cur, "room", "full", "all", "", io.Discard); err != nil {
		t.Fatal(err)
	}
	id, _ := followedAs(w.cur, "room")
	if err := Post(ctx, w.cur, "room", "comment", "hello", "", "", nil, io.Discard); !errors.Is(err, ErrNoName) {
		t.Fatalf("no name: %v", err)
	}

	if _, err := SetParticipant(w.cur, "plumb"); err != nil {
		t.Fatal(err)
	}

	if err := Post(ctx, w.cur, "room", "comment", "hello", "", "", nil, io.Discard); err != nil {
		t.Fatal(err)
	}

	fresh, _ := StoreFromEnv(w.cur)
	for e, err := range fresh.Scan(ctx, id.ID, 0, 0) {
		if err != nil {
			t.Fatal(err)
		}

		if got := speakerOf(e); got != "plumb (acct-krasaee-3b36f1ecf177#b88576ad)" {
			t.Fatalf("shown as %q", got)
		}

		return
	}

	t.Fatal("no row")
}

// The start asks a session with no name to choose one; nothing is made
// from the folder.
func TestSessionStartAsksForAName(t *testing.T) {
	w, cwd := personSeat(t, "statefs", "person")
	t.Chdir(cwd)
	prev := agentHost
	t.Cleanup(func() { agentHost = prev })
	agentHost = func() string { return "claude-code" }
	got := sessionStart(context.Background(), w.cur, true)
	if !strings.Contains(got, "This session has no name, so it cannot post") || strings.Contains(got, "Your name here is") || Participant(w.cur) != "" {
		t.Fatalf("start text %q", got)
	}
}

// A session with no name takes the name of its first join; a terminal does not.
func TestAJoinNameNamesASessionWithNone(t *testing.T) {
	w, _ := personSeat(t, "statefs", "agent")
	if !nameFromJoin(w.cur, "cove") || Participant(w.cur) != "cove" {
		t.Fatalf("name %q", Participant(w.cur))
	}

	none := w.cur
	none.Session = ""
	if nameFromJoin(none, "cove") {
		t.Fatal("there is no session to name")
	}

	tab, _, _, _ := viewerWorld(t)
	markSeat(tab)
	if nameFromJoin(tab, "cove") || Participant(tab) != "" {
		t.Fatalf("a terminal took the name %q", Participant(tab))
	}
}
