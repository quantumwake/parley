package plugin

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/naming"
	"github.com/quantumwake/parley/pkg/store"
)

// seedLegacy fills a file store with what an older parley made (no class),
// one channel made today, and two namespaces that are not parley's.
func seedLegacy(t *testing.T, dir string) {
	t.Helper()
	fs, err := store.NewFile(dir)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for name, scope := range map[string]store.Scope{
		"platform":              {"kind": "conversation", "mode": "shared", "name": "platform"},
		"ren/2026-11-01/repo#1": {"kind": "conversation", "mode": "agent", "session": "s1", "agent": "ren"},
		"ren/2026-11-02/repo#2": {"kind": "conversation", "mode": "agent", "session": "s2", "agent": "ren"},
		"design":                naming.Shared{Name: "design"}.Scope(),
		"app-logs":              {"kind": "log", "records": "app"},
		"raw":                   {"firm": "x"},
	} {
		if _, err := fs.Open(ctx, name, scope); err != nil {
			t.Fatal(err)
		}
	}
}

func classOf(t *testing.T, dir, name string) any {
	t.Helper()
	fs, err := store.NewFile(dir)
	if err != nil {
		t.Fatal(err)
	}

	all, err := fs.Find(context.Background(), store.Scope{}, 0)
	if err != nil {
		t.Fatal(err)
	}

	for _, ns := range all {
		if ns.DisplayName == name {
			return ns.Scope[naming.ClassKey]
		}
	}

	t.Fatalf("%s not in the store", name)
	return nil
}

func TestClassifyDryRunThenApply(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	t.Setenv("STATEFS_AI_STORE", "file:"+dir)
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	seedLegacy(t, dir)
	env := Env{DataDir: t.TempDir(), IdentityPath: filepath.Join(t.TempDir(), "none")}
	before, err := os.ReadFile(filepath.Join(dir, "namespaces.json"))
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Classify(ctx, env, true, &out); err != nil {
		t.Fatal(err)
	}

	after, _ := os.ReadFile(filepath.Join(dir, "namespaces.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("--dry-run changed the store")
	}

	for _, line := range []string{
		"6 namespaces owned by this identity",
		"would set class [private, session]",
		"would set class [shared]",
		"left alone: already has a class",
		"left alone: not parley's",
		"dry run: nothing was changed",
	} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("dry run output lacks %q:\n%s", line, out.String())
		}
	}

	out.Reset()
	if err := Classify(ctx, env, false, &out); err != nil {
		t.Fatal(err)
	}

	t.Logf("parley classify:\n%s", out.String())
	for name, want := range map[string]any{
		"platform":              []any{"shared"},
		"ren/2026-11-01/repo#1": []any{"private", "session"},
		"ren/2026-11-02/repo#2": []any{"private", "session"},
		"design":                []any{"shared"},
		"app-logs":              nil,
		"raw":                   nil,
	} {
		if got := classOf(t, dir, name); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: class = %#v, want %#v", name, got, want)
		}
	}

	if !strings.Contains(out.String(), "set class [private, session]") || strings.Contains(out.String(), "dry run") {
		t.Fatalf("apply output:\n%s", out.String())
	}
}

// `parley create` on a channel an older parley made gives it its class.
func TestCreateSharedClassifiesALegacyChannel(t *testing.T) {
	naming.ForgetClassAttempts()
	t.Cleanup(naming.ForgetClassAttempts)
	ctx := context.Background()
	dir := t.TempDir()
	t.Setenv("STATEFS_AI_STORE", "file:"+dir)
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	seedLegacy(t, dir)
	env := Env{DataDir: t.TempDir(), IdentityPath: filepath.Join(t.TempDir(), "none")}
	if err := CreateShared(ctx, env, "platform", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	if got := classOf(t, dir, "platform"); !reflect.DeepEqual(got, []any{"shared"}) {
		t.Fatalf("class = %#v", got)
	}
}

func TestMayRescope(t *testing.T) {
	for _, c := range []struct {
		caps []string
		want bool
	}{
		{nil, true}, // a token from before capabilities: the seat decides
		{[]string{"read", "write", "own"}, true},
		{[]string{"read", "write"}, false},
		{[]string{}, false},
		{[]string{"read", "write", "manage"}, false}, // manage counts only on an admin seat
	} {
		if got := mayRescope(Claims{Caps: c.caps}); got != c.want {
			t.Fatalf("caps %v: %v, want %v", c.caps, got, c.want)
		}
	}

	if !mayRescope(Claims{IsAdmin: true, Caps: []string{"read", "manage"}}) {
		t.Fatal("an admin with manage may re-scope")
	}
}

// The channels `parley list` finds this identity owns get their class,
// unless its key may not re-scope: then nothing is sent.
func TestClassifyOwnedFromAListing(t *testing.T) {
	naming.ForgetClassAttempts()
	t.Cleanup(naming.ForgetClassAttempts)
	ctx := context.Background()
	st := store.NewFake()
	for _, name := range []string{"a", "b", "c"} {
		if _, err := st.Open(ctx, name, store.Scope{"kind": "conversation", "mode": "shared", "name": name}); err != nil {
			t.Fatal(err)
		}
	}

	owned, _ := st.Find(ctx, store.Scope{}, 0)
	classifyOwned(ctx, st, Claims{Caps: []string{"read", "write"}}, owned)
	for _, ns := range owned {
		if _, has := ns.Scope[naming.ClassKey]; has {
			t.Fatalf("%s classed by a key without own", ns.DisplayName)
		}
	}

	classifyOwned(ctx, st, Claims{Caps: []string{"read", "write", "own"}}, owned)
	after, _ := st.Find(ctx, store.Scope{}, 0)
	for _, ns := range after {
		if got := ns.Scope[naming.ClassKey]; !reflect.DeepEqual(got, []string{"shared"}) {
			t.Fatalf("%s: class = %#v", ns.DisplayName, got)
		}
	}
}
