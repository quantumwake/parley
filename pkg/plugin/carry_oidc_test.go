package plugin

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/store"
)

// oidcCarryWorld is the case that failed for real: a session that lived in
// the legacy keypair layout (armed, a handle, three channels) is taken over
// by an oidc profile, a person's sign-in, pinned for its folder. env is
// resolved the way a hook resolves it (EnvFromProcess). Only the first
// channel is readable for the new identity. signedIn false leaves the
// profile with no sign-in yet.
func oidcCarryWorld(t *testing.T, signedIn bool) (w *carryWorld, env Env, hits *atomic.Int32, readableID string) {
	t.Helper()
	w = newCarryWorld(t)
	hits = new(atomic.Int32)
	dir := exchangeDirectory(t, "x", "demo.alice", hits)
	writeLegacyConfig(t, Config{Directory: dir.URL}) // legacy: the same installation

	readableID = w.channel("alpha", 4)
	carryFollow(t, w.old, "alpha", readableID, "digest", 2)
	carryFollow(t, w.old, "secret-one", "ns-other-org-1", "full", 0)
	carryFollow(t, w.old, "secret-two", "ns-other-org-2", "full", 0)
	if err := Arm(w.old); err != nil {
		t.Fatal(err)
	}

	if _, err := SetParticipant(w.old, "champion"); err != nil {
		t.Fatal(err)
	}

	carryAge(t, w.old, time.Hour)

	paths := oidcProfile(t, "sso", dir.URL)
	SetProfileFlag("sso")
	env = EnvFromProcess()
	env.Session = w.sid
	if signedIn {
		signIn(t, paths, "subject-1", "x", time.Now().Add(time.Hour), "r")
		env = EnvFromProcess()
		env.Session = w.sid
		recordSeat(env, signInBefore(env), Claims{Sub: "demo.alice"})
	}

	if !UsesOIDC(env) {
		t.Fatal("the profile is not oidc")
	}

	return w, env, hits, readableID
}

// The text an agent reads, from the oidc profile, and what is on disk.
func TestAnOIDCProfileTakingOverALegacySessionKeepsItsSeat(t *testing.T) {
	w, env, hits, readable := oidcCarryWorld(t, true)
	if authorOf(env) != "demo.alice" {
		t.Fatalf("author %q", authorOf(env))
	}

	prev := carryStore
	t.Cleanup(func() { carryStore = prev })
	carryStore = func(Env) (store.Store, error) { return w.st, nil }

	line := sessionStart(context.Background(), env, true)
	want := "This session changed profile (legacy → sso): kept armed, the name champion, and 1 channel. Not readable here: 2 channels."
	if !strings.Contains(line, want) {
		t.Fatalf("start text %q", line)
	}

	for _, name := range []string{"secret-one", "secret-two", "ns-other-org"} {
		if strings.Contains(line, name) {
			t.Fatalf("the text names %q", name)
		}
	}

	if !rewakeArmed(env) || Participant(env) != "champion" {
		t.Fatal("armed and the handle were not carried")
	}

	subs := Subscriptions(env)
	if len(subs) != 1 || subs[0].ID != readable || subs[0].Cursor != 2 || subs[0].Mode != "digest" {
		t.Fatalf("follows %+v", subs)
	}

	_ = hits // sessionStart's own calls (server check) may reach the fake directory
}

// The rewake hook starts beside the session start and may win: its carry
// alone arms the session and follows the channel, and the session start
// that comes after still says it.
func TestTheRewakeHooksCarryAloneCoversAnOIDCSession(t *testing.T) {
	w, env, _, readable := oidcCarryWorld(t, true)
	prev := carryStore
	t.Cleanup(func() { carryStore = prev })
	carryStore = func(Env) (store.Store, error) { return w.st, nil }

	carryProfileState(context.Background(), env) // what RewakeHook runs before it reads the armed marker
	if !rewakeArmed(env) || len(Subscriptions(env)) != 1 {
		t.Fatal("the rewake hook would find the session unarmed")
	}

	line := sessionStart(context.Background(), env, true)
	if !strings.Contains(line, "kept armed, the name champion, and 1 channel") {
		t.Fatalf("the start did not say it: %q", line)
	}

	if s, ok := subOfID(Subscriptions(env), readable); !ok || s.Cursor != 2 {
		t.Fatalf("%+v", s)
	}
}

// No sign-in yet: the carry does nothing, writes nothing, sends nothing and
// starts no sign-in. The next start, after `parley login`, still carries.
func TestACarryWithNoSignInDoesNothingAndRunsAtTheNextStart(t *testing.T) {
	w, env, hits, _ := oidcCarryWorld(t, false)
	calls := countStoreCalls(t, w)
	line := sessionStart(context.Background(), env, true)
	if !strings.Contains(line, "not signed in") || strings.Contains(line, "changed profile") {
		t.Fatalf("start text %q", line)
	}

	carryProfileState(context.Background(), env)
	if calls.Load() != 0 || hits.Load() != 0 {
		t.Fatalf("store calls %d, directory requests %d", calls.Load(), hits.Load())
	}

	if _, err := os.Stat(carriedPath(env)); err == nil {
		t.Fatal("a note was written before there was a sign-in")
	}

	if rewakeArmed(env) || len(Subscriptions(env)) != 0 {
		t.Fatal("state was carried without a sign-in")
	}

	// The user signs in; the next start carries.
	signIn(t, env.Profile.Paths, "subject-1", "x", time.Now().Add(time.Hour), "r")
	env = EnvFromProcess()
	env.Session = w.sid
	recordSeat(env, signInBefore(env), Claims{Sub: "demo.alice"})
	carryStore = func(Env) (store.Store, error) { return w.st, nil }
	if line := sessionStart(context.Background(), env, true); !strings.Contains(line, "changed profile (legacy → sso)") {
		t.Fatalf("the next start did not carry: %q", line)
	}
}

// A signed-in profile whose directory does not answer keeps the channels
// for the next start, and says so.
func TestAnOIDCCarryWhoseDirectoryIsDownRetries(t *testing.T) {
	_, env, _, _ := oidcCarryWorld(t, true)
	prev := carryStore
	t.Cleanup(func() { carryStore = prev })
	carryStore = func(Env) (store.Store, error) { return nil, os.ErrDeadlineExceeded }
	carryProfileState(context.Background(), env)
	note, ok := readCarried(env)
	if !ok || len(note.Retry) != 3 || !rewakeArmed(env) {
		t.Fatalf("note %+v armed=%v", note, rewakeArmed(env))
	}
}

// The legacy config decides in the oidc case too: with another directory in
// it, the oidc profile is another installation and nothing is asked.
func TestAnOIDCProfileOnAnotherInstallationKeepsNoChannels(t *testing.T) {
	w, env, _, _ := oidcCarryWorld(t, true)
	writeLegacyConfig(t, Config{Directory: "https://rig.example.com"})
	calls := countStoreCalls(t, w)
	line := sessionStart(context.Background(), env, true)
	if calls.Load() != 0 || !strings.Contains(line, "Another installation: channels are not kept.") || len(Subscriptions(env)) != 0 {
		t.Fatalf("store calls %d, text %q", calls.Load(), line)
	}
}
