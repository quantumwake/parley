package plugin

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/store"
)

// countingStore counts every call that would reach a directory.
type countingStore struct {
	store.Store
	calls *atomic.Int32
}

func (c countingStore) Head(ctx context.Context, ns string) (store.Position, error) {
	c.calls.Add(1)
	return c.Store.Head(ctx, ns)
}

func (c countingStore) Find(ctx context.Context, f store.Scope, n int) ([]store.Namespace, error) {
	c.calls.Add(1)
	return c.Store.Find(ctx, f, n)
}

// countStoreCalls replaces the carry's store with one that counts, for the
// test's length. The builder itself counts too: a request that is never
// made needs no store.
func countStoreCalls(t *testing.T, w *carryWorld) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	prev := carryStore
	t.Cleanup(func() { carryStore = prev })
	carryStore = func(Env) (store.Store, error) {
		calls.Add(1)
		return countingStore{w.st, &calls}, nil
	}

	return &calls
}

// Another installation: not one request, and the rest still carries.
func TestAnotherInstallationIsNeverAskedAboutTheseChannelIds(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	writeLegacyConfig(t, Config{Directory: "https://rig.example.com"})

	calls := countStoreCalls(t, w)
	w.carry()
	if n := calls.Load(); n != 0 {
		t.Fatalf("%d requests went to the new directory", n)
	}

	if !rewakeArmed(w.cur) || Participant(w.cur) != "champion" || len(Subscriptions(w.cur)) != 0 {
		t.Fatal("armed and the handle carry; no channel does")
	}

	want := "This session changed profile (legacy → new): kept armed and the name champion. Another installation: channels are not kept."
	if got := carryNotice(w.cur); got != " "+want {
		t.Fatalf("notice %q", got)
	}
}

// An unknown directory for the old profile counts as another one.
func TestAnUnknownOldDirectoryKeepsNoChannels(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	writeLegacyConfig(t, Config{})

	calls := countStoreCalls(t, w)
	w.carry()
	if calls.Load() != 0 || len(Subscriptions(w.cur)) != 0 {
		t.Fatalf("requests %d, follows %d", calls.Load(), len(Subscriptions(w.cur)))
	}
}

// The same installation written two ways is one installation.
func TestTheSameDirectoryWrittenTwoWaysKeepsChannels(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	w.cur.Directory = "http://Rig.Example.com:80/"
	writeLegacyConfig(t, Config{Directory: "HTTP://rig.example.com"})

	w.carry()
	if n := len(Subscriptions(w.cur)); n != 2 {
		t.Fatalf("follows %d", n)
	}
}

func TestSameInstallation(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"https://a.io", "https://A.io/", true},
		{"https://a.io:443", "https://a.io", true},
		{"http://a.io:8080", "http://a.io", false},
		{"http://a.io", "https://a.io", false},
		{"", "", false},
		{"http://a.io", "", false},
		{"not a url", "not a url", false},
	} {
		if got := sameInstallation(c.a, c.b); got != c.want {
			t.Errorf("%q %q: %v", c.a, c.b, got)
		}
	}
}

// The legacy layout's directory is read from the legacy file, also when the
// process acts for a named profile. With no directory in the config, the
// enrolled identity file's record is the next proof. The environment is
// not: it says where THIS process goes, not where the old profile was.
func TestTheLegacyDirectoryComesFromLegacyRecordsOnly(t *testing.T) {
	w := newCarryWorld(t)
	t.Setenv("STATEFS_DIRECTORY", "http://127.0.0.1:1")
	if got := legacyDirectory(); got != "http://127.0.0.1:1" {
		t.Fatalf("from the legacy config: %q", got)
	}

	writeLegacyConfig(t, Config{})
	if got := legacyDirectory(); got != "" {
		t.Fatalf("the environment is not a record of the old profile: %q", got)
	}

	// The identity file the legacy config names records its directory.
	f, err := identityfile.Read(w.old.IdentityPath)
	if err != nil {
		t.Fatal(err)
	}

	writeLegacyConfig(t, Config{Identity: w.old.IdentityPath})
	if got := legacyDirectory(); got != f.Directory || got == "" {
		t.Fatalf("from the identity file: %q", got)
	}

	// An identity file with no directory proves nothing.
	f.Directory = ""
	if err := identityfile.Write(w.old.IdentityPath, f); err != nil {
		t.Fatal(err)
	}

	if got := legacyDirectory(); got != "" {
		t.Fatalf("unknown must stay unknown: %q", got)
	}
}
