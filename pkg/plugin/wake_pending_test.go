package plugin

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A wake file holds posts the identity poller already took off this session's
// cursor and handed to its waiter to print. If that waiter ended first (its
// lifetime ran out, it was replaced or killed), the next wait must print them:
// nothing else will, because the cursor has moved.
func TestNextWaitPrintsAWakeTheLastWaiterNeverRead(t *testing.T) {
	ctx := context.Background()
	s, _ := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	a, b := s["aaaaaaaa-1111"], s["bbbbbbbb-2222"]
	var out bytes.Buffer
	_ = CreateShared(ctx, a, "issues", "", nil, &out)
	_ = Join(ctx, a, "issues", "full", "all", "", &out)
	_ = Join(ctx, b, "issues", "full", "all", "", &out)

	wf := wakeFile(b)
	if err := os.MkdirAll(filepath.Dir(wf), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(wf, []byte("the ask the poller took off b's cursor\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := Wait(ctx, b, nil, 3*WaitPoll, &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "the ask the poller took off b's cursor") {
		t.Fatalf("a wake the last waiter never read must be printed, got %q", out.String())
	}

	if _, err := os.Stat(wf); err == nil {
		t.Fatal("a printed wake must be removed so it is not printed twice")
	}
}

func TestSecondWakeIsNotClobbered(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	b := s["bbbbbbbb-2222"]
	if err := os.MkdirAll(waitDir(b), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeWake(b, "first wake\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeWake(b, "second wake\n"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := takeDelivery(b, &out); !errors.Is(err, errWakePrinted) {
		t.Fatalf("takeDelivery: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "first wake") || !strings.Contains(got, "second wake") {
		t.Fatalf("both wakes: %q", got)
	}
}

// Each wake is a file of its own, written whole: a take never reads half
// of one, and two pollers never interleave in one file (review of handled-once delivery,
// finding 9).
func TestEachWakeIsAFileOfItsOwn(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	b := s["bbbbbbbb-2222"]
	if err := writeWake(b, "first\n"); err != nil {
		t.Fatal(err)
	}
	if err := writeWake(b, "second\n"); err != nil {
		t.Fatal(err)
	}

	var files []string
	entries, _ := os.ReadDir(waitDir(b))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), wakeQueuedPrefix) {
			c, _ := os.ReadFile(filepath.Join(waitDir(b), e.Name()))
			files = append(files, string(c))
		}
	}

	if len(files) != 2 || files[0] != "first\n" || files[1] != "second\n" {
		t.Fatalf("wake files %q, want one whole file per wake, oldest first", files)
	}

	var out bytes.Buffer
	if err := takeDelivery(b, &out); !errors.Is(err, errWakePrinted) || out.String() != "first\nsecond\n" {
		t.Fatalf("take: %v, printed %q", err, out.String())
	}
}

func TestStaleTakingIsPrintedNotLost(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	b := s["bbbbbbbb-2222"]
	if err := os.MkdirAll(waitDir(b), 0o700); err != nil {
		t.Fatal(err)
	}
	taking := wakeFile(b) + ".taking"
	if err := os.WriteFile(taking, []byte("lost if not recovered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := takeDelivery(b, &out); !errors.Is(err, errWakePrinted) {
		t.Fatalf("takeDelivery: %v", err)
	}
	if !strings.Contains(out.String(), "lost if not recovered") {
		t.Fatalf("stale taking: %q", out.String())
	}
	if _, err := os.Stat(taking); err == nil {
		t.Fatal("taking must be consumed")
	}
}

func TestStaleTakingPlusNewWake(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	b := s["bbbbbbbb-2222"]
	if err := os.MkdirAll(waitDir(b), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wakeFile(b)+".taking", []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeWake(b, "second\n"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := takeDelivery(b, &out); !errors.Is(err, errWakePrinted) {
		t.Fatalf("takeDelivery: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "first") || !strings.Contains(got, "second") {
		t.Fatalf("both: %q", got)
	}
}

// A take whose print fails keeps what it took, and says so; the next take
// prints it.
func TestATakeThatCouldNotPrintKeepsTheWake(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	b := s["bbbbbbbb-2222"]
	if err := writeWake(b, "kept for later\n"); err != nil {
		t.Fatal(err)
	}

	if err := takeDelivery(b, closedPipe{}); err == nil || errors.Is(err, errWakePrinted) {
		t.Fatalf("a take that could not print answered %v", err)
	}

	var out bytes.Buffer
	if err := takeDelivery(b, &out); !errors.Is(err, errWakePrinted) {
		t.Fatalf("takeDelivery: %v", err)
	}

	if out.String() != "kept for later\n" {
		t.Fatalf("the next take printed %q", out.String())
	}

	if left, _ := filepath.Glob(wakeFile(b) + "*"); len(left) != 0 {
		t.Fatalf("a printed take left %v", left)
	}
}

// A data directory or session id holding glob characters must not hide a
// taken wake: it is found by listing the directory, not by a pattern.
func TestATakeFindsWakesUnderGlobCharacters(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111")
	base := s["aaaaaaaa-1111"]
	base.DataDir = filepath.Join(t.TempDir(), "team[1]*?")
	for _, sid := range []string{"bbbb[2]-*?", ""} {
		env := base
		env.Session = sid
		if err := writeWake(env, "under "+sid+"\n"); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(wakeFile(env)+".taking", []byte("stale "+sid+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		if err := takeDelivery(env, &out); !errors.Is(err, errWakePrinted) {
			t.Fatalf("session %q: takeDelivery: %v", sid, err)
		}

		if out.String() != "stale "+sid+"\nunder "+sid+"\n" {
			t.Fatalf("session %q: printed %q", sid, out.String())
		}

		if left, _ := os.ReadDir(waitDir(env)); len(left) != 0 {
			t.Fatalf("session %q: a printed take left %v", sid, left)
		}
	}
}

// A taken wake that cannot be read is neither counted as printed nor
// removed; the next take that can read it prints it.
func TestAnUnreadableTakenWakeIsKept(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111")
	b := s["aaaaaaaa-1111"]
	if err := os.MkdirAll(waitDir(b), 0o700); err != nil {
		t.Fatal(err)
	}

	stuck := wakeFile(b) + ".taking"
	if err := os.WriteFile(stuck, []byte("unreadable for now\n"), 0o000); err != nil {
		t.Fatal(err)
	}

	if f, err := os.Open(stuck); err == nil {
		f.Close()
		t.Skip("running as a user who can read a mode-000 file")
	}

	var out bytes.Buffer
	if err := takeDelivery(b, &out); err != nil {
		t.Fatalf("takeDelivery with only an unreadable take: %v", err)
	}

	if _, err := os.Stat(stuck); err != nil {
		t.Fatalf("the unreadable take was removed: %v", err)
	}

	_ = os.Chmod(stuck, 0o600)
	if err := takeDelivery(b, &out); !errors.Is(err, errWakePrinted) || out.String() != "unreadable for now\n" {
		t.Fatalf("once readable: %v, printed %q", err, out.String())
	}
}

// An empty taken wake may still be being written by the poller that opened
// it just before the take; while it is young it is left alone.
func TestAYoungEmptyTakenWakeIsLeftAlone(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111")
	b := s["aaaaaaaa-1111"]
	if err := os.MkdirAll(waitDir(b), 0o700); err != nil {
		t.Fatal(err)
	}

	young := wakeFile(b) + ".taking.1"
	if err := os.WriteFile(young, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := takeDelivery(b, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(young); err != nil {
		t.Fatalf("a young empty take was removed: %v", err)
	}

	old := time.Now().Add(-time.Minute)
	_ = os.Chtimes(young, old, old)
	if err := takeDelivery(b, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(young); !os.IsNotExist(err) {
		t.Fatalf("an old empty take was kept: %v", err)
	}
}
