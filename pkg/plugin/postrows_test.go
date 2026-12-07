package plugin

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/quantumwake/statefs/pkg/identityfile"
)

// ReadPosts answers the fields a screen draws, the same posts `parley
// read` prints, and where the next read starts.
func TestReadPostsAnswersTheFieldsAScreenDraws(t *testing.T) {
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

	if err := Join(ctx, env, "platform", "full", "all", "lead", &out); err != nil {
		t.Fatal(err)
	}

	if err := Post(ctx, env, "platform", "comment", "## hello\n\nfirst", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if err := Post(ctx, env, "platform", "request", "take the flaky test", "bob", "", nil, &out, WithStage("build", "")); err != nil {
		t.Fatal(err)
	}

	posts, next, err := ReadPosts(ctx, env, "platform", -1, 80)
	if err != nil {
		t.Fatal(err)
	}

	if len(posts) != 2 {
		t.Fatalf("%d posts, want 2: %+v", len(posts), posts)
	}

	first, req := posts[0], posts[1]
	if first.Kind != "comment" || first.Text != "## hello\n\nfirst" || first.Identity != "alice" || first.Participant != "lead" || first.Session != env.Session {
		t.Fatalf("first post: %+v", first)
	}

	if req.Kind != "request" || req.Stage != "build" || req.To != "bob" || req.Pos <= first.Pos || req.At.IsZero() {
		t.Fatalf("the request: %+v", req)
	}

	if req.Speaker != speakerOfRow(req) {
		t.Fatalf("speaker %q", req.Speaker)
	}

	if err := Post(ctx, env, "platform", "answer", "on it", "", req.ID, nil, &out); err != nil {
		t.Fatal(err)
	}

	more, after, err := ReadPosts(ctx, env, "platform", next, 0)
	if err != nil {
		t.Fatal(err)
	}

	if len(more) != 1 || more[0].ReplyTo != req.ID || after != next+1 {
		t.Fatalf("a read from %d: %+v, next %d", next, more, after)
	}

	tail, _, err := ReadPosts(ctx, env, "platform", -1, 1)
	if err != nil || len(tail) != 1 || tail[0].Kind != "answer" {
		t.Fatalf("the last row: %+v, %v", tail, err)
	}
}

// speakerOfRow is the name `parley read` prints for a row's author.
func speakerOfRow(p PostRow) string {
	return p.Participant + " (" + p.Identity + "#" + shortSession(p.Session) + ")"
}

// Unread is the rows past each followed conversation's cursor, by id.
func TestUnreadCountsPastTheCursor(t *testing.T) {
	ctx := context.Background()
	t.Setenv("STATEFS_AI_STORE", "file:"+t.TempDir())
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	mk := func(user string) Env {
		dir := t.TempDir()
		f, _ := identityfile.Generate(user)
		_ = identityfile.Write(filepath.Join(dir, "identity"), f)
		return Env{DataDir: dir, IdentityPath: filepath.Join(dir, "identity")}
	}

	a, b := mk("alice"), mk("bob")
	var out bytes.Buffer
	if err := CreateShared(ctx, a, "platform", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if err := Join(ctx, b, "platform", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}

	for _, text := range []string{"one", "two", "three"} {
		if err := Post(ctx, a, "platform", "comment", text, "", "", nil, &out); err != nil {
			t.Fatal(err)
		}
	}

	subs := Subscriptions(b)
	if got := Unread(ctx, b); len(subs) != 1 || got[subs[0].ID] != 3 {
		t.Fatalf("unread %v", got)
	}

	if err := Read(ctx, b, "platform", -1, false, 0, &out); err != nil {
		t.Fatal(err)
	}

	if got := Unread(ctx, b); got[subs[0].ID] != 0 {
		t.Fatalf("after a read: unread %v", got)
	}
}
