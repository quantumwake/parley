package plugin

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"
)

// badRowWorld is a channel with a request, a row that will not decode, and
// another request.
func badRowWorld(t *testing.T) (env Env, id string) {
	t.Helper()
	ctx, dir, rows := context.Background(), t.TempDir(), t.TempDir()
	t.Setenv("STATEFS_AI_STORE", "file:"+rows)
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	f, _ := identityfile.Generate("alice")
	_ = identityfile.Write(filepath.Join(dir, "identity"), f)
	env = Env{DataDir: dir, IdentityPath: filepath.Join(dir, "identity"), Session: "alice-session-0001"}
	var out bytes.Buffer
	if err := CreateShared(ctx, env, "platform", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	post := func(kind, text string) {
		if err := Post(ctx, env, "platform", kind, text, "", "", nil, &out); err != nil {
			t.Fatal(err)
		}
	}
	post("request", "before the row")
	files, _ := filepath.Glob(filepath.Join(rows, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("row files: %v", files)
	}

	fh, err := os.OpenFile(files[0], os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(`not a row` + "\n"); err != nil {
		t.Fatal(err)
	}
	fh.Close()

	post("request", "after the row")
	st, _ := StoreFromEnv(env)
	id, err = resolveShared(ctx, env, st, "platform")
	if err != nil {
		t.Fatal(err)
	}
	return env, id
}

// One row that will not decode does not close the board: the work before and
// after it is shown, and the board says that a row is missing from it, also
// when it comes from the cache.
func TestTheBoardGoesPastARowThatWillNotDecode(t *testing.T) {
	env, id := badRowWorld(t)
	st, _ := StoreFromEnv(env)
	for _, from := range []string{"the rows", "the cache"} {
		l, err := foldWork(context.Background(), env, st, id, "platform")
		if err != nil {
			t.Fatalf("from %s: %v", from, err)
		}

		if l.Next != 3 || len(l.Items) != 2 || !slices.Equal(l.Unread, []int64{1}) {
			t.Fatalf("from %s: next %d, %d items, unread %v", from, l.Next, len(l.Items), l.Unread)
		}

		if last := l.Items[l.Order[1]]; last.Pos != 2 {
			t.Errorf("from %s: the row after it is at %d, want 2", from, last.Pos)
		}
	}

	var out bytes.Buffer
	if err := ListWork(context.Background(), env, []string{"platform"}, WorkFilter{}, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"before the row", "after the row", "1 row cannot be read, the last at @1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("parley work does not say %q:\n%s", want, out.String())
		}
	}
}

// Every other reader goes past it too, and counts it in the position.
func TestTheReadersGoPastARowThatWillNotDecode(t *testing.T) {
	ctx := context.Background()
	env, id := badRowWorld(t)
	posts, next, err := ReadPosts(ctx, env, "platform", 0, 0)
	if err != nil || next != 3 || len(posts) != 2 || posts[1].Pos != 2 {
		t.Errorf("ReadPosts: %+v, next %d, %v", posts, next, err)
	}

	if page, err := ReadPostPage(ctx, env, "platform", 0, 0); err != nil || page.Skipped != 1 {
		t.Errorf("ReadPostPage: skipped %d, %v", page.Skipped, err)
	}

	var out bytes.Buffer
	if err := Replay(ctx, env, id, 0, false, "", &out); err != nil || !strings.Contains(out.String(), "3 rows") {
		t.Errorf("Replay: %v\n%s", err, out.String())
	}

	for _, wait := range []time.Duration{0, time.Millisecond} {
		out.Reset()
		if err := Read(ctx, env, "platform", 0, true, wait, &out); err != nil || !strings.Contains(out.String(), "before the row") || !strings.Contains(out.String(), "after the row") {
			t.Errorf("Read, wait %s: %v\n%s", wait, err, out.String())
		}
	}

	// A read that moves the cursor leaves nothing behind: the next has no rows.
	for i, want := range []bool{true, false} {
		out.Reset()
		if err := Read(ctx, env, "platform", -1, false, 0, &out); err != nil || strings.Contains(out.String(), "after the row") != want {
			t.Errorf("read %d from the cursor: %v\n%s", i+1, err, out.String())
		}
	}

	if cur, ok := ownCursor(env, "platform"); !ok || cur != 3 {
		t.Errorf("the cursor is %d (%v), want 3", cur, ok)
	}
}

// The checks before a write use it: a request older than the row is not
// claimed, and one after it is.
func TestAPostChecksForARowThatWillNotDecode(t *testing.T) {
	ctx := context.Background()
	env, id := badRowWorld(t)
	st, _ := StoreFromEnv(env)
	l, err := foldWork(ctx, env, st, id, "platform")
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Post(ctx, env, "platform", "claim", "mine", "", l.Order[0], nil, &out); err == nil || !strings.Contains(err.Error(), "cannot prove the card's state") {
		t.Errorf("a card before the row: %v", err)
	}

	if err := Post(ctx, env, "platform", "claim", "mine", "", l.Order[1], nil, &out); err != nil {
		t.Errorf("a card after the row: %v", err)
	}
}
