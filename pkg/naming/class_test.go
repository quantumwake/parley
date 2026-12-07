package naming

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/store"
)

// Every scope parley builds carries its class.
func TestScopesCarryClass(t *testing.T) {
	cases := map[string]struct {
		scope store.Scope
		want  []string
	}{
		"shared":  {Shared{Name: "platform"}.Scope(), []string{"shared"}},
		"session": {Conversation{Session: "s1", Agent: "a1", Started: time.Now()}.Scope(), []string{"private", "session"}},
		"agent":   {AgentScope("architect", "claude", "laptop"), []string{"private", "agent"}},
		"persona": {PersonaScope("architect"), []string{"persona"}},
	}
	for name, c := range cases {
		if got := c.scope[ClassKey]; !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%s: class = %#v, want %#v", name, got, c.want)
		}

		// The builder's class and the backfill's mapping must agree, or a
		// backfilled namespace would differ from a new one.
		if got, ok := ClassFor(c.scope); !ok || !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%s: ClassFor = %v %v, want %v", name, got, ok, c.want)
		}
	}

	// Each call gets its own slice: a caller appending to one class must
	// not change the next namespace's.
	a := Shared{Name: "x"}.Scope()[ClassKey].([]string)
	a[0] = "changed"
	if got := (Shared{Name: "y"}).Scope()[ClassKey].([]string)[0]; got != "shared" {
		t.Fatalf("class slices are shared between scopes: %q", got)
	}
}

// Every legacy shape parley made maps to the class a new one would get;
// anything that is not parley's maps to nothing.
func TestClassForLegacyShapes(t *testing.T) {
	cases := []struct {
		name  string
		scope store.Scope
		want  []string
	}{
		{"channel", store.Scope{"kind": "conversation", "mode": "shared", "name": "platform"}, []string{"shared"}},
		{"console channel", store.Scope{"kind": "conversation", "mode": "shared", "name": "ops", "converted_from": "data"}, []string{"shared"}},
		{"session record", store.Scope{"kind": "conversation", "mode": "agent", "session": "s1", "agent": "ren"}, []string{"private", "session"}},
		{"session record before mode", store.Scope{"kind": "conversation", "session": "s1"}, []string{"private", "session"}},
		{"agent", store.Scope{"kind": "agent", "persona": "architect"}, []string{"private", "agent"}},
		{"persona", store.Scope{"kind": "persona", "name": "architect"}, []string{"persona"}},
		{"conversation with no mode or session", store.Scope{"kind": "conversation"}, nil},
		{"conversation with another mode", store.Scope{"kind": "conversation", "mode": "broadcast"}, nil},
		{"console activity log", store.Scope{"kind": "log", "records": "agent"}, nil},
		{"console data", store.Scope{"kind": "data"}, nil},
		{"raw SDK namespace", store.Scope{"firm": "x"}, nil},
		{"no scope", nil, nil},
		{"kind not a string", store.Scope{"kind": 7}, nil},
	}
	for _, c := range cases {
		got, ok := ClassFor(c.scope)
		if ok != (c.want != nil) || !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%s: ClassFor = %v %v, want %v", c.name, got, ok, c.want)
		}
	}
}

// legacyFixture is one store holding every shape: what parley made before
// the class, what it makes now, what someone else made.
type legacyFixture struct {
	st  *store.Fake
	ids map[string]string
}

func newLegacyFixture(t *testing.T) legacyFixture {
	t.Helper()
	ctx := context.Background()
	f := legacyFixture{st: store.NewFake(), ids: map[string]string{}}
	for name, scope := range map[string]store.Scope{
		"legacy-channel": {"kind": "conversation", "mode": "shared", "name": "legacy-channel"},
		"legacy-session": {"kind": "conversation", "mode": "agent", "session": "s1", "agent": "ren"},
		"modeless":       {"kind": "conversation", "session": "s0"},
		"legacy-agent":   {"kind": "agent", "persona": "architect"},
		"legacy-persona": {"kind": "persona", "name": "architect"},
		"custom-class":   {"kind": "conversation", "mode": "shared", "name": "custom-class", "class": []any{"team"}},
		"empty-class":    {"kind": "conversation", "mode": "agent", "session": "s2", "class": []any{}},
		"new-channel":    Shared{Name: "new-channel"}.Scope(),
		"activity-log":   {"kind": "log", "records": "agent"},
		"raw-data":       {"firm": "x"},
		"unknown-mode":   {"kind": "conversation", "mode": "broadcast"},
	} {
		ns, err := f.st.Open(ctx, name, scope)
		if err != nil {
			t.Fatal(err)
		}

		f.ids[name] = ns.ID
	}

	return f
}

func (f legacyFixture) scopeOf(t *testing.T, name string) store.Scope {
	t.Helper()
	all, err := f.st.Find(context.Background(), store.Scope{}, 0)
	if err != nil {
		t.Fatal(err)
	}

	for _, ns := range all {
		if ns.ID == f.ids[name] {
			return ns.Scope
		}
	}

	t.Fatalf("%s not found", name)
	return nil
}

func (f legacyFixture) all(t *testing.T) []store.Namespace {
	t.Helper()
	all, err := f.st.Find(context.Background(), store.Scope{}, 0)
	if err != nil {
		t.Fatal(err)
	}

	return all
}

func TestBackfillMapsEachLegacyShape(t *testing.T) {
	f := newLegacyFixture(t)
	r := Backfill(context.Background(), f.st, f.all(t), false)

	want := map[string]any{
		"legacy-channel": []string{"shared"},
		"legacy-session": []string{"private", "session"},
		"modeless":       []string{"private", "session"},
		"legacy-agent":   []string{"private", "agent"},
		"legacy-persona": []string{"persona"},
		"custom-class":   []any{"team"}, // someone else's class stays
		"empty-class":    []any{},       // an empty class is still a choice
		"new-channel":    []string{"shared"},
		"activity-log":   nil, // not parley's: untouched
		"raw-data":       nil,
		"unknown-mode":   nil,
	}
	for name, cls := range want {
		got, has := f.scopeOf(t, name)[ClassKey]
		if cls == nil {
			if has {
				t.Fatalf("%s: not parley's, but got class %v", name, got)
			}

			continue
		}

		if !reflect.DeepEqual(got, cls) {
			t.Fatalf("%s: class = %#v, want %#v", name, got, cls)
		}
	}

	if r.Scanned != 11 || r.Count(Classified) != 5 || r.Count(HasClass) != 3 || r.Count(NotParleys) != 3 {
		t.Fatalf("report = %+v", r)
	}

	if r.Classes["private, session"] != 2 || r.Classes["shared"] != 1 || r.Classes["private, agent"] != 1 || r.Classes["persona"] != 1 {
		t.Fatalf("classes = %v", r.Classes)
	}

	// Run twice, nothing more to do: the backfill is idempotent.
	again := Backfill(context.Background(), f.st, f.all(t), false)
	if again.Count(Classified) != 0 || again.Count(HasClass) != 8 {
		t.Fatalf("second pass = %+v", again)
	}
}

func TestBackfillDryRunChangesNothing(t *testing.T) {
	f := newLegacyFixture(t)
	before := fmt.Sprint(f.all(t))
	cs := &countingStore{Store: f.st}
	r := Backfill(context.Background(), cs, f.all(t), true)
	if cs.describes.Load() != 0 {
		t.Fatalf("dry run wrote %d times", cs.describes.Load())
	}

	if after := fmt.Sprint(f.all(t)); after != before {
		t.Fatalf("dry run changed the store:\nbefore %s\nafter  %s", before, after)
	}

	if r.Count(WouldClassify) != 5 || r.Count(Classified) != 0 || r.Classes["private, session"] != 2 {
		t.Fatalf("dry-run report = %+v", r)
	}
}

// A refusal (the caller is not the owner, or its key lacks own) and any
// other failure are outcomes, never a panic or an error, and change
// nothing.
func TestBackfillSwallowsRefusals(t *testing.T) {
	for _, c := range []struct {
		err  error
		want Outcome
	}{
		{fmt.Errorf("%w: HTTP 403 not yours", store.ErrRefused), Refused},
		{fmt.Errorf("%w: HTTP 401", store.ErrUnauthenticated), Refused},
		{errors.New("connection reset"), Failed},
	} {
		f := newLegacyFixture(t)
		cs := &countingStore{Store: f.st, fail: c.err}
		r := Backfill(context.Background(), cs, f.all(t), false)
		if r.Count(c.want) != 5 || r.Count(Classified) != 0 {
			t.Fatalf("%v: report = %+v", c.err, r)
		}

		if _, has := f.scopeOf(t, "legacy-channel")[ClassKey]; has {
			t.Fatalf("%v: a refused change landed", c.err)
		}
	}
}

func TestEnsureClassOncePerProcess(t *testing.T) {
	ctx := context.Background()
	f := newLegacyFixture(t)
	ForgetClassAttempts()
	t.Cleanup(ForgetClassAttempts)
	cs := &countingStore{Store: f.st}
	byName := map[string]store.Namespace{}
	for _, ns := range f.all(t) {
		byName[ns.DisplayName] = ns
	}

	if got := EnsureClass(ctx, cs, byName["legacy-channel"]); got != Classified {
		t.Fatalf("first open = %s", got)
	}

	if got := f.scopeOf(t, "legacy-channel")[ClassKey]; !reflect.DeepEqual(got, []string{"shared"}) {
		t.Fatalf("class = %#v", got)
	}

	// The caller keeps its copy from before the write; opening it again in
	// the same process makes no second write.
	stale := byName["legacy-session"]
	stale.Scope = store.Scope{"kind": "conversation", "mode": "agent", "session": "s1"}
	if got := EnsureClass(ctx, cs, stale); got != Classified {
		t.Fatalf("session = %s", got)
	}

	if got := EnsureClass(ctx, cs, stale); got != AlreadyTried {
		t.Fatalf("second open = %s", got)
	}

	// Not parley's, or classed already: no call at all.
	for name, want := range map[string]Outcome{"activity-log": NotParleys, "raw-data": NotParleys, "custom-class": HasClass, "new-channel": HasClass} {
		if got := EnsureClass(ctx, cs, byName[name]); got != want {
			t.Fatalf("%s = %s, want %s", name, got, want)
		}
	}

	if n := cs.describes.Load(); n != 2 {
		t.Fatalf("describes = %d, want 2", n)
	}

	// A refusal is answered once and not asked again.
	cs.fail = fmt.Errorf("%w: HTTP 403", store.ErrRefused)
	if got := EnsureClass(ctx, cs, byName["legacy-agent"]); got != Refused {
		t.Fatalf("refused = %s", got)
	}

	if got := EnsureClass(ctx, cs, byName["legacy-agent"]); got != AlreadyTried {
		t.Fatalf("refused again = %s", got)
	}

	if n := cs.describes.Load(); n != 3 {
		t.Fatalf("describes = %d, want 3", n)
	}
}

// countingStore counts scope merges and can refuse them.
type countingStore struct {
	store.Store
	fail      error
	describes atomic.Int32
}

func (c *countingStore) Describe(ctx context.Context, ns string, labels store.Scope) error {
	c.describes.Add(1)
	if c.fail != nil {
		return c.fail
	}

	return c.Store.Describe(ctx, ns, labels)
}

// A failure is not an answer: the next use tries again, and a cancelled
// ctx sends nothing at all.
func TestEnsureClassRetriesAfterAFailure(t *testing.T) {
	ForgetClassAttempts()
	t.Cleanup(ForgetClassAttempts)
	ctx := context.Background()
	f := newLegacyFixture(t)
	cs := &countingStore{Store: f.st, fail: errors.New("HTTP 503")}
	var ns store.Namespace
	for _, n := range f.all(t) {
		if n.DisplayName == "legacy-channel" {
			ns = n
		}
	}

	if got := EnsureClass(ctx, cs, ns); got != Failed {
		t.Fatalf("first = %s", got)
	}

	done, cancel := context.WithCancel(ctx)
	cancel()
	if got := EnsureClass(done, cs, ns); got != Failed || cs.describes.Load() != 1 {
		t.Fatalf("cancelled ctx = %s after %d writes", got, cs.describes.Load())
	}

	cs.fail = nil
	if got := EnsureClass(ctx, cs, ns); got != Classified {
		t.Fatalf("retry = %s", got)
	}
}
