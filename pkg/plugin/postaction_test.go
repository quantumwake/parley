package plugin

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
)

// `parley post --action` stores only the fields of the gateway's spec, and
// refuses at post time what the gateway could not read.
func TestPostActionIsStrict(t *testing.T) {
	ctx := context.Background()
	env, _, _ := workSessions(t)
	for _, c := range []struct {
		kind, action, want string
	}{
		{"ask_merge", "", "--action is required"},
		{"ask_merge", "repo=acme/app,pr=42,head=154bec2", "head as the full commit id"},
		{"ask_merge", "repo=acme/app,pr=x,head=" + testHead, "not a PR number"},
		{"ask_merge", "repo=acme/app,pr=42,head=" + testHead + ",color=red", "not key=value"},
		{"ask_merge", "repo=acme/app,pr=42,pr=43,head=" + testHead, "stands twice"},
		{"ask_merge", "kind=release,repo=acme/app,pr=42,head=" + testHead, "does not agree"},
		{"ask_merge", "repo=acme/app,pr=42,head=" + testHead + ",tag=v1", "no tag and no target"},
		{"ask_release", "repo=acme/app,tag=v1.2.3", "head as the full commit id"},
		{"ask_delete", "repo=acme/app", "target of at most 200"},
		{"ask_delete", "target=a `b`", "no backtick"},
		{"ask_approval", "target=x", "only for ask_merge"},
		{"comment", "target=x", "only for ask_merge"},
	} {
		err := postErr(env, c.kind, "May I?", "", WithAction(c.action))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %q: %v, want %q", c.kind, c.action, err, c.want)
		}
	}

	if err := postErr(env, "ask_delete", "May I?", "", WithAction("target=namespace orders, eu,repo=acme/app")); err != nil {
		t.Fatal(err)
	}

	if err := postErr(env, "ask_merge", "Merge?", "", WithAction(" kind=merge,repo=acme/app,pr=42,head="+testHead)); err != nil {
		t.Fatal(err)
	}

	posts, _, err := ReadPosts(ctx, env, "issues", 0, 80)
	if err != nil || len(posts) != 2 {
		t.Fatalf("%v %+v", err, posts)
	}

	var out bytes.Buffer
	if err := Read(ctx, env, "issues", 0, true, 0, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		" action:kind=delete,repo=acme/app,target=namespace_orders,_eu ",
		" action:kind=merge,repo=acme/app,pr=42,head=" + testHead + " ",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("parley read does not show %q:\n%s", want, out.String())
		}
	}
}

// The stored action is the gateway's JSON: pr is a number, and no other key.
func TestPostActionStoresTheSpecFields(t *testing.T) {
	a, err := postAction(event.KindPostAskMerge, testAction)
	if err != nil {
		t.Fatal(err)
	}

	content := map[string]any{"action": a}
	if got := actionNote(content); got != " action:kind=merge,repo=acme/app,pr=42,head="+testHead {
		t.Errorf("note %q", got)
	}

	if got := actionNote(map[string]any{"action": map[string]any{"kind": "merge", "Repo": "x"}}); got != " action:unreadable" {
		t.Errorf("an unreadable action: %q", got)
	}

	if got := actionNote(map[string]any{}); got != "" {
		t.Errorf("no action: %q", got)
	}

	if a, err := postAction(event.KindPostComment, ""); a != nil || err != nil {
		t.Errorf("a comment: %v %v", a, err)
	}
}
