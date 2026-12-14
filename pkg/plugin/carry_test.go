package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/store"
)

// carryWorld is a machine with a legacy layout (the old profile) and one
// named profile "new" (the current one), a file store both can read, and
// one session id that lives in both.
type carryWorld struct {
	t     *testing.T
	st    *store.File
	old   Env // the legacy profile's view of the session
	cur   Env // the new profile's view of the same session
	sid   string
	store string
}

const carrySID = "b88576ad-0000-4000-8000-000000000001"

func newCarryWorld(t *testing.T) *carryWorld {
	t.Helper()
	home := profileWorld(t)
	storeDir := t.TempDir()
	st, err := store.NewFile(storeDir)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("STATEFS_AI_STORE", "file:"+storeDir) // the legacy profile reads the environment
	makeProfile(t, "new", "http://127.0.0.1:1", nil)

	ident := func(name, dir string) string {
		f, _ := identityfile.Generate(name)
		f.Directory = "http://127.0.0.1:1"
		path := filepath.Join(dir, "identity")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		if err := identityfile.Write(path, f); err != nil {
			t.Fatal(err)
		}

		return path
	}

	oldData := filepath.Join(home, ".statefs-ai")
	newData := profile.PathsFor("new").Data
	w := &carryWorld{t: t, st: st, sid: carrySID, store: storeDir}
	w.old = Env{Profile: Profile{Name: profile.Legacy}, DataDir: oldData, Session: carrySID, IdentityPath: ident("legacy-agent", filepath.Join(home, "ids", "old"))}
	w.cur = Env{Profile: Profile{Name: "new"}, DataDir: newData, Session: carrySID, IdentityPath: ident("acct-krasaee-3b36f1ecf177", filepath.Join(home, "ids", "new")), FileStore: "file:" + storeDir}
	w.cur.Directory = "http://127.0.0.1:1"
	w.old.Directory = "http://127.0.0.1:1"
	// The legacy layout names the same installation in its config file.
	writeLegacyConfig(t, Config{Directory: "http://127.0.0.1:1"})
	// The process really acts for the named profile, as a hook does after a
	// pin: reading "the config" then gives the NEW profile's, never legacy's.
	SetProfileFlag("new")

	return w
}

// channel makes a channel in the store with n rows, and returns its id.
func (w *carryWorld) channel(name string, rows int) string {
	w.t.Helper()
	ns, err := w.st.Open(context.Background(), name, store.Scope{"kind": "conversation"})
	if err != nil {
		w.t.Fatal(err)
	}

	for i := 0; i < rows; i++ {
		if _, err := w.st.Append(context.Background(), ns.ID, []event.Event{{ID: event.NewID(), TSMs: time.Now().UnixMilli(), Source: event.SourceClaudeCode, Kind: event.KindPostComment}}, false); err != nil {
			w.t.Fatal(err)
		}
	}

	return ns.ID
}

// follow records a follow in env, as a session that joined it.
func carryFollow(t *testing.T, env Env, name, id, mode string, cursor int64) {
	t.Helper()
	if err := saveSub(env, Subscription{Name: name, ID: id, Mode: mode, DigestPick: "all", Cursor: cursor, JoinedMs: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
}

// age moves every file of the session's state in env back in time.
func carryAge(t *testing.T, env Env, by time.Duration) {
	t.Helper()
	when := time.Now().Add(-by)
	_ = filepath.Walk(filepath.Join(sessionsDir(env), env.Session), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			_ = os.Chtimes(p, when, when)
		}

		return nil
	})
}

func (w *carryWorld) carry() { carryProfileState(context.Background(), w.cur) }

func idsOf(subs []Subscription) []string {
	var out []string
	for _, s := range subs {
		out = append(out, s.ID)
	}

	return out
}

func subOfID(subs []Subscription, id string) (Subscription, bool) {
	for _, s := range subs {
		if s.ID == id {
			return s, true
		}
	}

	return Subscription{}, false
}

// seatedOld gives the old profile an armed session with a handle and three
// follows: a (readable), b (readable, digest, cursor 2) and a channel the
// new identity cannot read.
func (w *carryWorld) seatedOld() (a, b, ghost string) {
	w.t.Helper()
	a, b, ghost = w.channel("alpha", 3), w.channel("bravo", 5), "ns-secret-org-channel"
	carryFollow(w.t, w.old, "alpha", a, "full", 1)
	carryFollow(w.t, w.old, "bravo", b, "digest", 2)
	carryFollow(w.t, w.old, "old-org-secret-room", ghost, "full", 0)
	if err := Arm(w.old); err != nil {
		w.t.Fatal(err)
	}

	if _, err := SetParticipant(w.old, "champion"); err != nil {
		w.t.Fatal(err)
	}

	carryAge(w.t, w.old, time.Hour)
	return a, b, ghost
}

// The case seen live: the same session, another profile. It keeps being
// armed, keeps its name, and follows what the new identity can read, from
// where it had read, in the mode it had.
func TestAProfileChangeKeepsArmedTheHandleAndTheReadableChannels(t *testing.T) {
	w := newCarryWorld(t)
	a, b, _ := w.seatedOld()
	w.carry()

	if !rewakeArmed(w.cur) {
		t.Fatal("the session is armed under the new profile")
	}

	if h := Participant(w.cur); h != "champion" {
		t.Fatalf("handle %q", h)
	}

	subs := Subscriptions(w.cur)
	if len(subs) != 2 {
		t.Fatalf("follows %v, want the two readable channels", idsOf(subs))
	}

	sb, _ := subOfID(subs, b)
	if sb.Mode != "digest" || sb.Cursor != 2 || sb.Participant != "champion" {
		t.Fatalf("bravo: %+v (mode and the old cursor stay, the handle is the session's)", sb)
	}

	if sa, _ := subOfID(subs, a); sa.Cursor != 1 {
		t.Fatalf("alpha cursor %d: the old cursor is where this session had read, not the head (3)", sa.Cursor)
	}

	want := "This session changed profile (legacy → new): kept armed, the name champion, and 2 channels. Not readable here: 1 channel."
	if got := carryNotice(w.cur); got != " "+want {
		t.Fatalf("notice %q", got)
	}

	if got := carryNotice(w.cur); got != "" {
		t.Fatalf("said again: %q", got)
	}
}

// Nothing of the old organization's channel name is written in the new
// profile: not in a subscription, not in a log, not in the note.
func TestAnUnreadableChannelIsNeverNamedInTheNewProfile(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	w.carry()
	_ = carryNotice(w.cur)
	_ = filepath.Walk(filepath.Dir(w.cur.DataDir), func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}

		b, _ := os.ReadFile(p)
		for _, secret := range []string{"old-org-secret-room", "ns-secret-org-channel"} {
			if strings.Contains(string(b), secret) {
				t.Errorf("%s holds %q", p, secret)
			}
		}

		return nil
	})
}

// A cursor past the head is a damaged file: the head is the safe place.
func TestACursorPastTheHeadStartsAtTheHead(t *testing.T) {
	w := newCarryWorld(t)
	a := w.channel("alpha", 3)
	carryFollow(t, w.old, "alpha", a, "full", 99)
	carryAge(t, w.old, time.Hour)
	w.carry()
	if s, ok := subOfID(Subscriptions(w.cur), a); !ok || s.Cursor != 3 {
		t.Fatalf("%+v %v", s, ok)
	}
}

// Only the same session id carries.
func TestADifferentSessionIdCarriesNothing(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	w.cur.Session = "ffffffff-0000-4000-8000-000000000002"
	w.carry()
	if rewakeArmed(w.cur) || Participant(w.cur) != "" || len(Subscriptions(w.cur)) != 0 {
		t.Fatal("another session's state was carried")
	}
}

// The user's disarm wins, in the old profile and in the new one.
func TestADisarmedSessionIsNeverArmedByACarry(t *testing.T) {
	for _, where := range []string{"old", "old-both", "new"} {
		t.Run(where, func(t *testing.T) {
			w := newCarryWorld(t)
			w.seatedOld()
			if where != "new" {
				if err := Disarm(w.old); err != nil {
					t.Fatal(err)
				}

				if where == "old-both" {
					// a damaged state: both markers are there
					if err := writeMarker(armedPath(w.old)); err != nil {
						t.Fatal(err)
					}
				}

				carryAge(t, w.old, time.Hour)
			} else {
				if err := writeMarker(disarmedPath(w.cur)); err != nil {
					t.Fatal(err)
				}

				carryAge(t, w.cur, 2*time.Hour)
			}

			w.carry()
			if markerSet(armedPath(w.cur)) {
				t.Fatalf("armed although disarmed in the %s profile", where)
			}

			if Participant(w.cur) != "champion" || len(Subscriptions(w.cur)) != 2 {
				t.Fatal("the rest still carries")
			}
		})
	}
}

// A handle the new session already has is not replaced.
func TestACarryKeepsTheHandleTheNewSessionHas(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	if _, err := SetParticipant(w.cur, "builder"); err != nil {
		t.Fatal(err)
	}

	carryAge(t, w.cur, 2*time.Hour)
	w.carry()
	if h := Participant(w.cur); h != "builder" {
		t.Fatalf("handle %q", h)
	}

	if strings.Contains(carryNotice(w.cur), "the name") {
		t.Fatal("it says it kept a name it did not carry")
	}
}

// State the new session built after the old one stopped is newer: nothing
// is carried over it.
func TestNewerStateInTheNewProfileIsLeftAlone(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	x := w.channel("xray", 1)
	carryFollow(t, w.cur, "xray", x, "full", 0)
	w.carry()
	if got := idsOf(Subscriptions(w.cur)); len(got) != 1 || got[0] != x {
		t.Fatalf("follows %v", got)
	}
}

// Once only: what the user does afterwards is not undone by the next start.
func TestASecondStartDoesNotCarryAgain(t *testing.T) {
	w := newCarryWorld(t)
	a, _, _ := w.seatedOld()
	w.carry()
	_ = carryNotice(w.cur)

	var out bytes.Buffer
	if err := Leave(w.cur, "alpha", &out); err != nil {
		t.Fatal(err)
	}

	if err := Disarm(w.cur); err != nil {
		t.Fatal(err)
	}

	w.carry()
	w.carry()
	if _, ok := subOfID(Subscriptions(w.cur), a); ok {
		t.Fatal("a channel the user left came back")
	}

	if markerSet(armedPath(w.cur)) {
		t.Fatal("armed again after a disarm")
	}

	if got := carryNotice(w.cur); got != "" {
		t.Fatalf("told again: %q", got)
	}
}

// A channel left by hand before the carry stays left.
func TestAChannelLeftByHandStaysLeft(t *testing.T) {
	w := newCarryWorld(t)
	a, b, _ := w.seatedOld()
	if err := writeJSONFile(sessionFile(w.cur, "alpha"), sessionState{Joined: false, Cursor: 1}); err != nil {
		t.Fatal(err)
	}

	w.carry()
	if got := idsOf(Subscriptions(w.cur)); len(got) != 1 || got[0] != b {
		t.Fatalf("follows %v, want only %s (not %s)", got, b, a)
	}
}

// Damaged or half-written old state is skipped; the good part carries.
func TestADamagedOldStateCarriesWhatIsGood(t *testing.T) {
	w := newCarryWorld(t)
	a, b, _ := w.seatedOld()
	if err := os.WriteFile(sessionFile(w.old, "bravo"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(handleFile(w.old), []byte("--help\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(subFile(w.old, "junk"), []byte("\x00\x01"), 0o600); err != nil {
		t.Fatal(err)
	}

	carryAge(t, w.old, time.Hour)
	w.carry()
	got := idsOf(Subscriptions(w.cur))
	if len(got) != 1 || got[0] != a {
		t.Fatalf("follows %v, want only %s (not the damaged %s)", got, a, b)
	}

	if Participant(w.cur) != "" {
		t.Fatal("a flag was carried as a handle")
	}
}

// Many starts at once (the session start and its rewake hook): one carry,
// one notice.
func TestConcurrentStartsCarryOnce(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	var wg sync.WaitGroup
	var mu sync.Mutex
	told := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w.carry()
			if carryNotice(w.cur) != "" {
				mu.Lock()
				told++
				mu.Unlock()
			}
		}()
	}

	wg.Wait()
	if told != 1 {
		t.Fatalf("told %d times", told)
	}

	if n := len(Subscriptions(w.cur)); n != 2 {
		t.Fatalf("follows %d", n)
	}

	if note, _ := readCarried(w.cur); note.Channels != 2 {
		t.Fatalf("note %+v", note)
	}
}

// The way back: the new profile's state, newer, comes back to legacy, and
// legacy keeps what it chose.
func TestLegacyToAProfileAndBack(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	w.carry()
	d := w.channel("delta", 2)
	carryFollow(t, w.cur, "delta", d, "full", 1)

	// back to the legacy profile: its own state is older than the new one's.
	carryAge(t, w.old, 3*time.Hour)
	carryProfileState(context.Background(), w.old)
	if _, ok := subOfID(Subscriptions(w.old), d); !ok {
		t.Fatal("the channel followed under the new profile is followed in legacy now")
	}

	if Participant(w.old) != "champion" {
		t.Fatalf("legacy handle %q", Participant(w.old))
	}

	if note, _ := readCarried(w.old); note.From != "new" {
		t.Fatalf("note %+v", note)
	}
}

// The cap holds: nothing past MaxSubscriptions is followed, and it is said.
func TestACarryStopsAtTheSubscriptionCap(t *testing.T) {
	w := newCarryWorld(t)
	for i := 0; i < MaxSubscriptions-1; i++ {
		id := w.channel("c"+string(rune('a'+i)), 0)
		carryFollow(t, w.cur, "c"+string(rune('a'+i)), id, "full", 0)
	}

	carryAge(t, w.cur, 5*time.Hour)
	for _, n := range []string{"one", "two", "three"} {
		carryFollow(t, w.old, n, w.channel(n, 1), "full", 0)
	}

	carryAge(t, w.old, time.Hour)
	w.carry()
	if got := len(Subscriptions(w.cur)); got != MaxSubscriptions {
		t.Fatalf("follows %d, want the cap %d", got, MaxSubscriptions)
	}

	if got := carryNotice(w.cur); !strings.Contains(got, "the limit is 20: 2 channels") {
		t.Fatalf("notice %q", got)
	}
}

// brokenHead is a store whose directory does not answer.
type brokenHead struct{ store.Store }

func (brokenHead) Head(context.Context, string) (store.Position, error) {
	return 0, errors.New("directory down")
}

// A channel that could not be checked is not followed and not given up on:
// the next start asks again.
func TestAnUncheckedChannelIsTriedAtTheNextStart(t *testing.T) {
	w := newCarryWorld(t)
	a := w.channel("alpha", 2)
	carryFollow(t, w.old, "alpha", a, "full", 1)
	carryAge(t, w.old, time.Hour)

	prev := carryStore
	t.Cleanup(func() { carryStore = prev })
	carryStore = func(Env) (store.Store, error) { return brokenHead{w.st}, nil }
	w.carry()
	if len(Subscriptions(w.cur)) != 0 {
		t.Fatal("followed a channel it could not check")
	}

	if got := carryNotice(w.cur); !strings.Contains(got, "Not checked yet") {
		t.Fatalf("notice %q", got)
	}

	// Called again at once (every Stop and the rewake hook call it): no new
	// check, and the try is not used up.
	w.carry()
	w.carry()
	carryStore = prev
	w.carry()
	if _, ok := subOfID(Subscriptions(w.cur), a); ok {
		t.Fatal("checked again before the wait was over")
	}

	soon := carryNow
	t.Cleanup(func() { carryNow = soon })
	carryNow = func() time.Time { return soon().Add(carryRetryEvery + time.Second) }
	w.carry()
	if s, ok := subOfID(Subscriptions(w.cur), a); !ok || s.Cursor != 1 {
		t.Fatalf("%+v %v", s, ok)
	}
}

// A default handle is not a choice: it does not travel.
func TestADefaultHandleDoesNotTravel(t *testing.T) {
	w := newCarryWorld(t)
	a := w.channel("alpha", 1)
	carryFollow(t, w.old, "alpha", a, "full", 0)
	if _, err := SetParticipant(w.old, "statefs"); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(autoHandlePath(w.old), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	carryAge(t, w.old, time.Hour)
	w.carry()
	if Participant(w.cur) != "" {
		t.Fatal("a default handle was carried as a choice")
	}
}

// Nothing but the three kinds of state crosses: not credentials, tokens,
// the spool or the wait record.
func TestACarryCopiesNoCredentialsOrRecordings(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	for _, rel := range []string{"tokens/t.json", "spool/s.jsonl", "cache/ticket", "identity"} {
		p := filepath.Join(w.old.DataDir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		_ = os.WriteFile(p, []byte("secret"), 0o600)
	}

	_ = writeJSONFile(waitFile(w.old), WaitState{PID: 1, StartedMs: 1})
	carryAge(t, w.old, time.Hour)
	w.carry()
	_ = filepath.Walk(w.cur.DataDir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			b, _ := os.ReadFile(p)
			if strings.Contains(string(b), "secret") {
				t.Errorf("%s was copied", p)
			}
		}

		return nil
	})

	if _, err := os.Stat(waitFile(w.cur)); err == nil {
		t.Fatal("the old wait record was copied")
	}
}

// A process with no session, a viewer (a person's terminal tab) and a
// refused profile carry nothing, although the old profile has state for
// their session id.
func TestATerminalAViewerAndARefusedProfileCarryNothing(t *testing.T) {
	cases := map[string]func(w *carryWorld) Env{
		"no session": func(w *carryWorld) Env { e := w.cur; e.Session = ""; return e },
		"viewer": func(w *carryWorld) Env {
			e := w.cur
			e.Session = derivedSession()
			old := w.old
			old.Session = e.Session
			_ = writeMarker(armedPath(old)) // state the viewer's id has in the old profile
			_ = writeJSONFile(sessionFile(old, "alpha"), sessionState{Joined: true})
			carryAge(t, old, time.Hour)
			return e
		},
		"refused": func(w *carryWorld) Env { e := w.cur; e.Refused = errors.New("profile refused"); return e },
	}

	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			w := newCarryWorld(t)
			w.seatedOld()
			env := mk(w)
			if name == "viewer" && !isViewer(env) {
				t.Fatal("the test session is not a viewer")
			}

			carryProfileState(context.Background(), env)
			if entries, err := os.ReadDir(w.cur.DataDir); err == nil && len(entries) > 0 {
				t.Fatalf("wrote %d entries in the new profile", len(entries))
			}
		})
	}
}

// A name the user gave a channel with `join --as` is a choice: the carry
// keeps it and does not replace it with the old session's handle.
func TestACarryKeepsANameGivenWithJoinAs(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	x := w.channel("xray", 1)
	carryFollow(t, w.cur, "xray", x, "full", 0)
	if err := writeJSONFile(sessionFile(w.cur, "xray"), sessionState{Joined: true, Participant: "reviewer"}); err != nil {
		t.Fatal(err)
	}

	carryAge(t, w.cur, 2*time.Hour)
	w.carry()
	if h := Participant(w.cur); h != "" {
		t.Fatalf("the session handle became %q", h)
	}

	if s, _ := subOfID(Subscriptions(w.cur), x); s.Participant != "reviewer" {
		t.Fatalf("the channel's name became %q", s.Participant)
	}
}

// A default (folder) handle does not travel as a channel's name either, so
// the new profile's own default is not blocked.
func TestADefaultHandleIsNotCopiedToTheCarriedChannels(t *testing.T) {
	w := newCarryWorld(t)
	a := w.channel("alpha", 1)
	carryFollow(t, w.old, "alpha", a, "full", 0)
	if _, err := SetParticipant(w.old, "statefs"); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(autoHandlePath(w.old), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	carryAge(t, w.old, time.Hour)
	w.carry()
	if s, ok := subOfID(Subscriptions(w.cur), a); !ok || s.Participant != "" {
		t.Fatalf("%+v %v", s, ok)
	}

	rememberKind(w.cur, Claims{Kind: "person"})
	if h := ensureDefaultHandle(w.cur, filepath.Join(t.TempDir(), "newfolder")); h != "newfolder" {
		t.Fatalf("the new profile's own default: %q", h)
	}
}

// The start text carries the notice, and a second start does not.
func TestSessionStartSaysWhatWasCarried(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	first := sessionStart(context.Background(), w.cur, true)
	want := "This session changed profile (legacy → new): kept armed, the name champion, and 2 channels. Not readable here: 1 channel."
	if !strings.Contains(first, want) {
		t.Fatalf("start text %q", first)
	}

	if strings.Contains(first, "old-org-secret-room") {
		t.Fatal("the start text names an unreadable channel")
	}

	if second := sessionStart(context.Background(), w.cur, true); strings.Contains(second, "changed profile") {
		t.Fatalf("said again: %q", second)
	}
}

// A session id that is a path never reaches outside the sessions directory.
func TestAnUnsafeSessionIdCarriesNothing(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	w.cur.Session = "../evil"
	old := w.old
	old.Session = "../evil"
	if err := writeMarker(armedPath(old)); err != nil { // state the path would reach
		t.Fatal(err)
	}

	w.carry()
	if _, err := os.Stat(filepath.Join(w.cur.DataDir, "subscriptions", "evil")); err == nil {
		t.Fatal("wrote outside the sessions directory")
	}
}

// The machine's own follows are inherited after the carry, not before: an
// inherited follow would make the session's state look current.
func TestTheCarryRunsBeforeTheMachineFollowsAreInherited(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	x := w.channel("xray", 1)
	machine := w.cur
	machine.Session = ""
	if err := writeJSONFile(subFile(machine, "xray"), Subscription{Name: "xray", ID: x, Mode: "full", DigestPick: "all"}); err != nil {
		t.Fatal(err)
	}

	got := sessionStart(context.Background(), w.cur, true)
	if !strings.Contains(got, "changed profile") {
		t.Fatalf("no carry: %q", got)
	}

	if n := len(Subscriptions(w.cur)); n != 3 {
		t.Fatalf("follows %d, want the two carried and the machine's", n)
	}
}

// writeLegacyConfig writes the legacy layout's config file directly. A
// test must not use SaveConfig for it: that writes the config of the
// profile the process acts for.
func writeLegacyConfig(t *testing.T, c Config) {
	t.Helper()
	b, _ := json.Marshal(c)
	path := legacyConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}
