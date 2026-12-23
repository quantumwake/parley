package plugin

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// A post of a kind this parley has no extension for (here post.vote, as a
// client with another extension writes it) is read and shown with its kind,
// and the board folds nothing from it. Writing one is refused: the kind is
// unknown, so it is never written unchecked (R86).
func TestAPostOfAKindWithNoExtensionIsShownAndNeverFolded(t *testing.T) {
	ctx := context.Background()
	t.Setenv("STATEFS_AI_STORE", "file:"+t.TempDir())
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	dir := t.TempDir()
	f, _ := identityfile.Generate("alice")
	_ = identityfile.Write(filepath.Join(dir, "identity"), f)
	env := Env{DataDir: dir, IdentityPath: filepath.Join(dir, "identity"), Session: "alice-session-0001"}

	var out bytes.Buffer
	if err := CreateShared(ctx, env, "platform", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if err := Post(ctx, env, "platform", "vote", "yes", "", "", nil, &out); !errors.Is(err, event.ErrUnknownKind) {
		t.Fatalf("a post of an unregistered kind: %v, want ErrUnknownKind", err)
	}

	// Another client, with an extension that registers post.vote, wrote
	// one. Its registration ends with the subtest.
	st, _ := StoreFromEnv(env)
	cid, _ := resolveShared(ctx, env, st, "platform")
	vote := event.Event{ID: event.NewID(), TSMs: 1, Source: "claude-code", Kind: "post.vote", Identity: "bob", Content: []byte(`{"text":"yes to the plan"}`)}
	t.Run("another client writes a vote", func(t *testing.T) {
		if err := event.RegisterKinds(event.KindRule{Kind: "post.vote"}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { event.ForgetKinds("post.vote") })

		if _, err := conversation.Attach(st, cid).Append(ctx, true, vote); err != nil {
			t.Fatal(err)
		}
	})
	if event.Known("post.vote") {
		t.Fatal("post.vote is still registered after the other client's subtest")
	}

	posts, _, err := ReadPosts(ctx, env, "platform", 0, 80)
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 || posts[0].Kind != "vote" || posts[0].Text != "yes to the plan" {
		t.Fatalf("read %+v, want the vote shown with its kind", posts)
	}

	l, err := foldWork(ctx, env, st, cid, "platform")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 0 || l.Effects[vote.ID] != "" {
		t.Fatalf("the board folded the vote: %d items, effect %q", len(l.Items), l.Effects[vote.ID])
	}

	out.Reset()
	if err := ListWork(ctx, env, []string{"platform"}, WorkFilter{All: true}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "yes to the plan") {
		t.Fatalf("parley work lists the vote:\n%s", out.String())
	}
}
