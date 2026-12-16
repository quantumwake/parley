package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/plugin"
)

// On a terminal whoami says everything the plain form says, in blocks.
func TestStyledWhoamiLosesNothing(t *testing.T) {
	env, _ := keypairWorld(t)
	plain := runWhoami(t, env)
	styled(t)
	out := runWhoami(t, env)
	t.Logf("styled whoami:\n%s", out)
	if !strings.HasPrefix(out, "✓ alice\n\nIdentity\n") {
		t.Fatalf("it does not begin with who this is:\n%s", out)
	}

	facts, hints, _ := strings.Cut(plain, "\n\n")
	for _, f := range plainFields(facts) {
		switch {
		case f.Key == "identity", f.Key == "exchange":
			continue // the first line
		case f.Key == "caps":
			f.Value = "read, write"
		case f.Key == "admin":
			f.Value = "no"
		}

		if !strings.Contains(out, "  "+f.Key+":") || !strings.Contains(out, f.Value+"\n") {
			t.Errorf("the terminal form lacks %s: %s", f.Key, f.Value)
		}
	}

	for _, h := range switchHints(env) {
		if !strings.Contains(out, h.cmd) || !strings.Contains(out, h.note) || !strings.Contains(hints, h.cmd) {
			t.Errorf("a hint is missing: %+v", h)
		}
	}
}

// A line nobody put in a block is still printed, in the last one.
func TestALineWithNoBlockIsNotLost(t *testing.T) {
	var out bytes.Buffer
	p := termui.NewStyled(&out, false)
	whoamiStyled(p, "identity: a\nexchange: ok\nadmin: true\nnew thing: 42\n", nil)
	if got := out.String(); !strings.Contains(got, "In use here\n  new thing: 42\n") || !strings.Contains(got, "yes") {
		t.Fatalf("%s", got)
	}
}

// status on a terminal has every plain line too; on a pipe it has no style.
func TestStyledStatusLosesNothing(t *testing.T) {
	env, _ := keypairWorld(t)
	var facts bytes.Buffer
	statusFacts(context.Background(), env, &facts)
	plain := stdoutOf(t, func() error { return cmdStatus(context.Background()) })
	if !strings.HasPrefix(plain, facts.String()) || strings.Contains(plain, "\x1b[") || strings.Contains(plain, "Settings") {
		t.Fatalf("status on a pipe:\n%s", plain)
	}

	styled(t)
	out := stdoutOf(t, func() error { return cmdStatus(context.Background()) })
	fields := plainFields(facts.String())
	if len(fields) < 10 {
		t.Fatalf("only %d lines were read back:\n%s", len(fields), facts.String())
	}

	for _, f := range fields {
		if !strings.Contains(out, "  "+f.Key+":") || !strings.Contains(out, f.Value+"\n") {
			t.Errorf("the terminal form lacks %s: %s\n%s", f.Key, f.Value, out)
		}
	}

	if !strings.Contains(out, "Recorded from this machine: 0") {
		t.Errorf("no count of recordings:\n%s", out)
	}
}

// list and subscriptions: a table on a terminal, the old lines on a pipe.
func TestStyledChannels(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("STATEFS_AI_STORE", "file:"+filepath.Join(tmp, "store"))
	env := plugin.Env{DataDir: filepath.Join(tmp, "data"), IdentityPath: filepath.Join(tmp, "none"), Session: "s1"}
	ctx := context.Background()
	if err := plugin.CreateShared(ctx, env, "issues", "what is broken\n✓ forged", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if err := plugin.Join(ctx, env, "issues", "digest", "", "rowan", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	show := func(f func(context.Context, plugin.Env) error) string {
		return stdoutOf(t, func() error { return f(ctx, env) })
	}
	list := func(ctx context.Context, env plugin.Env) error { return showChannels(ctx, env, "", "", os.Stdout) }
	following := func(ctx context.Context, env plugin.Env) error { return showFollowing(ctx, env, os.Stdout) }

	var want bytes.Buffer
	_ = plugin.ListShared(ctx, env, "", "", &want)
	if got := show(list); got != want.String() || !strings.HasPrefix(got, "name  ") {
		t.Fatalf("list on a pipe:\n%s", got)
	}

	if got := show(following); !strings.HasPrefix(got, "issues                       digest as rowan  cursor=") {
		t.Fatalf("subscriptions on a pipe: %q", got)
	}

	styled(t)
	if got := show(list); !strings.Contains(got, "NAME    ACCESS") || !strings.Contains(got, "digest    what is broken ✓ forged\n") {
		t.Fatalf("list on a terminal:\n%s", got)
	}

	if got := show(following); !strings.Contains(got, "NAME    UNREAD  MODE    AS     READ TO  ID") || !strings.Contains(got, "issues  0       digest  rowan") {
		t.Fatalf("subscriptions on a terminal:\n%s", got)
	}
}
