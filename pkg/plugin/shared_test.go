package plugin

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/statefs/pkg/identityfile"
)

// TestSharedExchange is plan oracle 3.6 on the fake store: A creates and
// posts a question, B joins and sees it injected at its next turn, B
// answers, A sees the answer, cursors advance, digest mode filters.
func TestInjectKeepsOverflowForTheNextTurn(t *testing.T) {
	ctx := context.Background()
	t.Setenv("STATEFS_AI_STORE", "file:"+t.TempDir())
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	mk := func(user string) Env {
		dir := t.TempDir()
		f, _ := identityfile.Generate(user)
		_ = identityfile.Write(filepath.Join(dir, "identity"), f)
		return Env{DataDir: dir, IdentityPath: filepath.Join(dir, "identity"), Session: user + "-session"}
	}
	a, b := mk("alice"), mk("bob")
	var out bytes.Buffer
	if err := CreateShared(ctx, a, "platform", "", nil, &out); err != nil {
		t.Fatal(err)
	}
	if err := Join(ctx, a, "platform", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}
	if err := Join(ctx, b, "platform", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}
	const extra = 3
	for i := 0; i < InjectMaxMessages+extra; i++ {
		text := fmt.Sprintf("overflow-post-%d", i)
		if err := Post(ctx, a, "platform", "comment", text, "", "", nil, &out); err != nil {
			t.Fatal(err)
		}
	}
	first := Inject(ctx, b)
	if !strings.Contains(first, "overflow-post-0") || strings.Contains(first, fmt.Sprintf("overflow-post-%d", InjectMaxMessages)) {
		t.Fatalf("first turn shows the budget, not the overflow: %q", first)
	}
	if !strings.Contains(first, "more in platform from @") {
		t.Fatalf("overflow names the conversation: %q", first)
	}
	second := Inject(ctx, b)
	if !strings.Contains(second, fmt.Sprintf("overflow-post-%d", InjectMaxMessages)) {
		t.Fatalf("next turn delivers what the budget held back: %q", second)
	}
	if strings.Contains(second, "more in platform") && !strings.Contains(second, fmt.Sprintf("overflow-post-%d", InjectMaxMessages+extra-1)) {
		t.Fatalf("the held posts were not all delivered: %q", second)
	}
}

func TestSharedExchange(t *testing.T) {
	ctx := context.Background()
	storeDir := t.TempDir()
	t.Setenv("STATEFS_AI_STORE", "file:"+storeDir)
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))

	mk := func(user string) Env {
		dir := t.TempDir()
		f, _ := identityfile.Generate(user)
		_ = identityfile.Write(filepath.Join(dir, "identity"), f)
		return Env{DataDir: dir, IdentityPath: filepath.Join(dir, "identity")}
	}
	a, b := mk("alice"), mk("bob")
	// Every process has a session now, and "mine" is "written in this
	// session": alice's posts are hers because her seat wrote them, not
	// because they carry her identity.
	a.Session = "alice-seat"
	var out bytes.Buffer

	if err := CreateShared(ctx, a, "platform", "the platform channel", []string{"ci"}, &out); err != nil {
		t.Fatal(err)
	}

	if err := Join(ctx, a, "platform", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}

	if err := Join(ctx, b, "platform", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}

	if err := Post(ctx, a, "platform", "question", "who owns the migrate race?", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	ctxB := Inject(ctx, b)
	if !strings.Contains(ctxB, "post.question alice") || !strings.Contains(ctxB, "migrate race") {
		t.Fatalf("B must see A's question: %q", ctxB)
	}

	if again := Inject(ctx, b); again != "" {
		t.Fatalf("cursor must advance: %q", again)
	}

	if Inject(ctx, a) != "" {
		t.Fatal("A must not be shown its own post")
	}

	qid := strings.Fields(strings.Split(ctxB, "(")[1])[0]
	qid = strings.TrimSuffix(qid, ")")
	if err := Post(ctx, b, "platform", "answer", "me, fix incoming", "alice", qid, nil, &out); err != nil {
		t.Fatal(err)
	}

	ctxA := Inject(ctx, a)
	if !strings.Contains(ctxA, "post.answer bob to:alice") {
		t.Fatalf("A must see B's answer addressed to it: %q", ctxA)
	}

	// Digest subscriber sees reports and status, and what is addressed to
	// them. An unaddressed comment is chatter, whoever wrote it.
	c := mk("carol")
	if err := Join(ctx, c, "platform", "digest", "all", "", &out); err != nil {
		t.Fatal(err)
	}

	agent := a
	agent.Session = "alice-session"
	if err := Join(ctx, agent, "platform", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}

	_ = Post(ctx, agent, "platform", "comment", "chatter", "", "", nil, &out)
	_ = Post(ctx, a, "platform", "report", "nightly: all green", "", "", nil, &out)
	ctxC := Inject(ctx, c)
	if strings.Contains(ctxC, "chatter") || !strings.Contains(ctxC, "all green") {
		t.Fatalf("digest must filter: %q", ctxC)
	}

	out.Reset()
	if err := ListShared(ctx, b, "ci", "", &out); err != nil || !strings.Contains(out.String(), "platform") || !strings.Contains(out.String(), "tenant") {
		t.Fatalf("list by tag: %v %s", err, out.String())
	}

	if err := Leave(b, "platform", &out); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(subFile(b, "platform")); !os.IsNotExist(err) {
		t.Fatal("leave must remove the subscription file")
	}
}

func TestJoinCap(t *testing.T) {
	ctx := context.Background()
	t.Setenv("STATEFS_AI_STORE", "file:"+t.TempDir())
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	env := Env{DataDir: t.TempDir(), IdentityPath: filepath.Join(t.TempDir(), "none")}
	var out bytes.Buffer
	for i := 0; i < MaxSubscriptions; i++ {
		name := "c" + string(rune('a'+i))
		_ = CreateShared(ctx, env, name, "", nil, &out)
		if err := Join(ctx, env, name, "full", "all", "", &out); err != nil {
			t.Fatal(err)
		}
	}

	_ = CreateShared(ctx, env, "one-too-many", "", nil, &out)
	if err := Join(ctx, env, "one-too-many", "full", "all", "", &out); err == nil || !strings.Contains(err.Error(), "cap") {
		t.Fatalf("21st subscription must be refused: %v", err)
	}
}

func TestListSharedPrintsTags(t *testing.T) {
	ctx := context.Background()
	t.Setenv("STATEFS_AI_STORE", "file:"+t.TempDir())
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	dir := t.TempDir()
	f, _ := identityfile.Generate("alice")
	_ = identityfile.Write(filepath.Join(dir, "identity"), f)
	env := Env{DataDir: dir, IdentityPath: filepath.Join(dir, "identity")}
	var out bytes.Buffer
	if err := CreateShared(ctx, env, "platform", "the platform channel", []string{"ci"}, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := ListShared(ctx, env, "", "", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "[ci]") {
		t.Fatalf("list must print tags, got %q", out.String())
	}
}

// TestARenamedConversationKeepsOneFollow: a conversation followed as
// "platform" and then reached by its new name is still one follow. Joining
// by the new name reuses the record, a post arrives once and shows under the
// new name, and leaving by the new name ends the follow.
func TestARenamedConversationKeepsOneFollow(t *testing.T) {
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
	for _, env := range []Env{a, b} {
		if err := Join(ctx, env, "platform", "full", "all", "", &out); err != nil {
			t.Fatal(err)
		}
	}

	followed, ok := readMachine(b, "platform")
	if !ok {
		t.Fatal("bob must follow platform")
	}

	// The rename, as bob's lookup now answers it: the new name is the same
	// conversation.
	NamesPut(b, "platform-2", followed.ID)
	if err := Join(ctx, b, "platform-2", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(subFile(b, "platform-2")); !os.IsNotExist(err) {
		t.Fatalf("a join by the new name must not write a second record: %v", err)
	}
	if subs := Subscriptions(b); len(subs) != 1 || subs[0].Shown() != "platform-2" {
		t.Fatalf("one follow, shown under its new name: %+v", subs)
	}

	if err := Post(ctx, a, "platform", "question", "after the rename?", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}
	got := Inject(ctx, b)
	if strings.Count(got, "after the rename?") != 1 || !strings.Contains(got, "[platform-2]") {
		t.Fatalf("the post must arrive once, under the new name: %q", got)
	}

	if err := Leave(b, "platform-2", &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(subFile(b, "platform")); !os.IsNotExist(err) {
		t.Fatalf("leave by the new name must end the follow: %v", err)
	}
}

// TestTwoRecordsForOneConversationDeliverOnce: a conversation joined again
// under its new name by an older parley has two records. Only the oldest is
// the follow, so its posts are not delivered twice.
func TestTwoRecordsForOneConversationDeliverOnce(t *testing.T) {
	env := Env{DataDir: t.TempDir()}
	for _, s := range []Subscription{
		{Name: "platform-2", ID: "ns-1", Mode: "full", JoinedMs: 2},
		{Name: "platform", ID: "ns-1", Mode: "full", JoinedMs: 1},
		{Name: "other", ID: "ns-2", Mode: "full", JoinedMs: 3},
	} {
		if err := saveSub(env, s); err != nil {
			t.Fatal(err)
		}
	}

	subs := Subscriptions(env)
	if len(subs) != 2 || subs[0].Name != "platform" || subs[1].Name != "other" {
		t.Fatalf("one follow per conversation, the oldest kept: %+v", subs)
	}
}

// TestRelabelFollowsTheNameLastUsed: reaching a follow by a new name labels
// it, by the name it was joined under clears the label, and an id is never
// taken for a name.
func TestRelabelFollowsTheNameLastUsed(t *testing.T) {
	env := Env{DataDir: t.TempDir()}
	s := Subscription{Name: "platform", ID: "0b0e7c1e-3d1a-4c55-9a51-6a3f7d2f9a10", Mode: "full", JoinedMs: 1}
	if err := saveSub(env, s); err != nil {
		t.Fatal(err)
	}

	shown := func() string {
		m, _ := readMachine(env, "platform")
		return m.Shown()
	}

	relabel(env, s, s.ID)
	if got := shown(); got != "platform" {
		t.Fatalf("an id is not a name: %q", got)
	}

	relabel(env, s, "platform-2")
	if got := shown(); got != "platform-2" {
		t.Fatalf("the new name: %q", got)
	}

	m, _ := readMachine(env, "platform")
	relabel(env, m, "Platform")
	if got := shown(); got != "platform" {
		t.Fatalf("the joined name clears the label: %q", got)
	}
}

// TestWaitFindsARenamedFollowByItsNewName: a follow relabelled after a
// rename is waited on by its new name as well as the one it was joined
// under (review).
func TestWaitFindsARenamedFollowByItsNewName(t *testing.T) {
	env := Env{DataDir: t.TempDir()}
	s := Subscription{Name: "platform", ID: "0b0e7c1e-3d1a-4c55-9a51-6a3f7d2f9a10", Mode: "full", JoinedMs: 1}
	if err := saveSub(env, s); err != nil {
		t.Fatal(err)
	}
	relabel(env, s, "platform-2")

	for _, name := range []string{"platform-2", "Platform-2", "platform"} {
		subs, err := waitSet(context.Background(), env, []string{name})
		if err != nil || len(subs) != 1 || subs[0].ID != s.ID {
			t.Fatalf("wait %q: %+v %v", name, subs, err)
		}
	}

	if _, err := waitSet(context.Background(), env, []string{"platform-3"}); err == nil {
		t.Fatal("a name the follow was never reached by is not followed")
	}
}
