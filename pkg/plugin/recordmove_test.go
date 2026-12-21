package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/spool"
	"github.com/quantumwake/parley/pkg/store"
)

// moveWorld is a machine with the legacy layout and a profile "new", each
// with its own store (two organizations), and one Claude session whose
// hooks and daemons are the real ones, run in this process.
type moveWorld struct {
	t          *testing.T
	ctx        context.Context
	stores     map[string]string // by profile label
	started    []string          // the profiles daemons were started for
	cwd        string
	sid        string
	transcript string
	lastOut    string
}

func newMoveWorld(t *testing.T) *moveWorld {
	t.Helper()
	home := profileWorld(t)
	prevQuiet, prevGrace, prevSpawn := quietWindow, awayGrace, daemonSpawn
	quietWindow, awayGrace = 200*time.Millisecond, 1500*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	w := &moveWorld{t: t, ctx: ctx, cwd: t.TempDir(), sid: "a8fbd728-20c0-4519-9199-0ae0cfe0837a",
		stores: map[string]string{"legacy": t.TempDir(), "new": t.TempDir()}}
	w.transcript = filepath.Join(home, w.sid+".jsonl")

	t.Setenv("STATEFS_AI_STORE", "file:"+w.stores["legacy"])
	paths := makeProfile(t, "new", "http://127.0.0.1:1", nil)
	writeIdentity(t, paths.DefaultIdentity, "new-me", "http://127.0.0.1:1")
	if err := os.MkdirAll(filepath.Dir(identityfile.DefaultPath()), 0o700); err != nil {
		t.Fatal(err)
	}

	writeIdentity(t, identityfile.DefaultPath(), "old-me", "http://127.0.0.1:1")
	if err := SaveConfig(Config{Directory: "http://127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}

	var daemons sync.WaitGroup
	daemonSpawn = func(env Env, in Input) error {
		if env.Profile.Named() {
			env.FileStore = "file:" + w.stores["new"]
		}

		env.Thinking = true
		w.started = append(w.started, env.Profile.Label())
		daemons.Add(1)
		go func() {
			defer daemons.Done()
			_ = RunDaemon(ctx, env, DaemonOptions{SessionID: in.SessionID, TranscriptPath: in.TranscriptPath, CWD: in.CWD, IdleTimeout: time.Minute})
		}()
		w.until("the daemon to start", func() bool { return daemonRunning(env, in.SessionID) })
		return nil
	}

	t.Cleanup(func() {
		cancel()
		daemons.Wait()
		quietWindow, awayGrace, daemonSpawn = prevQuiet, prevGrace, prevSpawn
	})
	return w
}

func (w *moveWorld) until(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}

	w.t.Fatalf("waited too long for %s", what)
}

func (w *moveWorld) hook(name string, extra map[string]any) {
	w.t.Helper()
	m := map[string]any{"hook_event_name": name, "session_id": w.sid, "cwd": w.cwd, "transcript_path": w.transcript}
	for k, v := range extra {
		m[k] = v
	}

	b, _ := json.Marshal(m)
	var out bytes.Buffer
	if err := Handle(w.ctx, EnvFromProcess(), bytes.NewReader(b), &out); err != nil {
		w.t.Fatal(err)
	}

	w.lastOut = out.String()
	time.Sleep(3 * time.Millisecond) // rows are ordered by the millisecond
}

// says is what the agent writes to the transcript: thinking and an answer.
func (w *moveWorld) says(tag string) {
	w.t.Helper()
	b, _ := json.Marshal(map[string]any{"type": "assistant", "uuid": tag, "sessionId": w.sid, "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "thinking", "thinking": tag + "-think"}, {"type": "text", "text": tag + "-say"}}}})
	f, err := os.OpenFile(w.transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		w.t.Fatal(err)
	}

	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		w.t.Fatal(err)
	}

	time.Sleep(3 * time.Millisecond)
}

// turn is a prompt, a tool call, and what the agent said.
func (w *moveWorld) turn(tag string) {
	w.t.Helper()
	w.hook("UserPromptSubmit", map[string]any{"prompt": tag + "-ask"})
	w.says(tag)
	w.hook("PostToolUse", map[string]any{"tool_name": "Bash", "tool_use_id": tag, "tool_input": map[string]any{"command": "x"}, "tool_response": map[string]any{"stdout": tag + "-out"}})
}

func (w *moveWorld) use(label string) {
	w.t.Helper()
	if err := profile.PinSession(w.sid, label); err != nil {
		w.t.Fatal(err)
	}
}

// env is the session's environment in the profile it acts for now.
func (w *moveWorld) env() Env {
	setProfileHints(w.sid, w.cwd)
	defer setProfileHints("", "")
	e := EnvFromProcess()
	e.Session = w.sid
	return e
}

func (w *moveWorld) record(on bool) {
	w.t.Helper()
	if _, err := SetRecording(w.env(), on, time.Now()); err != nil {
		w.t.Fatal(err)
	}

	time.Sleep(3 * time.Millisecond)
}

// log is every row one organization holds, as text.
func (w *moveWorld) log(label string) string {
	w.t.Helper()
	st, err := store.NewFile(w.stores[label])
	if err != nil {
		w.t.Fatal(err)
	}

	found, err := st.Find(context.Background(), nil, 100)
	if err != nil {
		w.t.Fatal(err)
	}

	var b strings.Builder
	for _, ns := range found {
		for e, err := range conversation.Attach(st, ns.ID).Scan(context.Background(), 0, 0) {
			if err != nil {
				w.t.Fatal(err)
			}

			b.WriteString(string(e.Kind) + " " + e.Identity + " " + string(e.Content) + "\n")
		}
	}

	return b.String()
}

func (w *moveWorld) arrives(label, text string) {
	w.t.Helper()
	w.until(text+" in "+label, func() bool { return strings.Contains(w.log(label), text) })
}

// without waits for longer than a daemon needs to read and deliver a line,
// and fails when an organization holds a text it must not have.
func (w *moveWorld) without(label string, texts ...string) {
	w.t.Helper()
	time.Sleep(1500 * time.Millisecond)
	got := w.log(label)
	for _, text := range texts {
		if strings.Contains(got, text) {
			w.t.Errorf("%s holds %q:\n%s", label, text, got)
		}
	}
}

// The session changes profile while it is open: each organization gets its
// own part, also from the old daemon, which still runs at that moment.
func TestAProfileChangeSplitsTheRecording(t *testing.T) {
	w := newMoveWorld(t)
	w.hook("SessionStart", map[string]any{"source": "startup"})
	w.turn("one")
	w.arrives("legacy", "one-say")
	old := w.env()

	w.says("last") // written just before the change, not read yet
	w.use("new")
	w.hook("SessionStart", map[string]any{"source": "resume"})
	w.turn("two")
	w.arrives("new", "two-say")
	w.arrives("legacy", "last-say")
	w.without("new", "one-", "last-")
	w.without("legacy", "two-")

	if got := w.log("new"); strings.Count(got, movedText) != 1 || !strings.HasPrefix(got, "session.start new-me") {
		t.Errorf("the new log opens with one line that says where it starts:\n%s", got)
	}

	if strings.Contains(w.log("new"), "legacy") || strings.Contains(w.log("new"), "old-me") {
		t.Error("the new log names the old profile")
	}

	w.until("the old daemon to stop", func() bool { return !daemonRunning(old, w.sid) })
	if !daemonRunning(w.env(), w.sid) {
		t.Error("the new daemon stopped too")
	}
}

// The old session ended first (a resume under another profile).
func TestAResumeUnderAnotherProfileRecordsOnlyWhatFollows(t *testing.T) {
	w := newMoveWorld(t)
	w.hook("SessionStart", map[string]any{"source": "startup"})
	w.turn("one")
	w.arrives("legacy", "one-say")
	w.hook("SessionEnd", map[string]any{"reason": "other"})
	old := w.env()
	w.until("the old daemon to end", func() bool { return !daemonRunning(old, w.sid) })

	w.use("new")
	w.hook("SessionStart", map[string]any{"source": "resume"})
	w.turn("two")
	w.arrives("new", "two-say")
	w.without("new", "one-")
	w.without("legacy", "two-")
}

// There and back: no part is lost, repeated, or in the wrong place. The
// way back starts in the middle of a turn, with no prompt.
func TestAProfileChangeAndBack(t *testing.T) {
	w := newMoveWorld(t)
	w.hook("SessionStart", map[string]any{"source": "startup"})
	w.turn("one")
	w.arrives("legacy", "one-say")
	old := w.env()
	w.use("new")
	w.turn("two")
	w.arrives("new", "two-say")
	w.until("the old daemon to stop", func() bool { return !daemonRunning(old, w.sid) })

	w.use("legacy")
	w.hook("PreToolUse", map[string]any{"tool_name": "Read", "tool_use_id": "r1"})
	w.says("three")
	w.arrives("legacy", "three-say")
	w.without("legacy", "two-")
	w.without("new", "one-", "three-")
	for _, text := range []string{"one-say", "one-think", "three-say"} {
		if n := strings.Count(w.log("legacy"), text); n != 1 {
			t.Errorf("%q is %d times in the old log", text, n)
		}
	}
}

// `parley record off` holds across the change, and what was said while it
// was off is in neither organization.
func TestRecordOffHoldsAcrossAProfileChange(t *testing.T) {
	w := newMoveWorld(t)
	w.hook("SessionStart", map[string]any{"source": "startup"})
	w.turn("one")
	w.arrives("legacy", "one-say")
	w.record(false)
	w.turn("secret")
	w.use("new")
	w.hook("SessionStart", map[string]any{"source": "resume"})
	w.turn("hidden")
	if r, _ := SessionRecording(w.env()); r.Recording() {
		t.Fatal("the change turned the recording on")
	}

	w.record(true)
	w.turn("two")
	w.arrives("new", "two-say")
	w.without("new", "one-", "secret-", "hidden-")

	// On in the new profile is the user's latest word, also on the way back.
	w.use("legacy")
	w.turn("three")
	w.arrives("legacy", "three-say")
	w.without("legacy", "secret-", "hidden-", "two-")
}

// `parley record off` given in the new profile before its first hook does
// not make the earlier part this profile's.
func TestASwitchBeforeTheFirstHookKeepsTheEarlierPartOut(t *testing.T) {
	w := newMoveWorld(t)
	w.hook("SessionStart", map[string]any{"source": "startup"})
	w.turn("one")
	w.arrives("legacy", "one-say")
	w.use("new")
	w.record(false)
	w.hook("PreToolUse", map[string]any{"tool_name": "Read", "tool_use_id": "r1"})
	w.record(true)
	w.turn("two")
	w.arrives("new", "two-say")
	w.without("new", "one-")
}

// When a file of the change cannot be written, or a switch cannot be read,
// the hook records nothing and starts no daemon. It says so once, and the
// next hook that can do it records again.
func TestAChangeThatCannotBeWrittenRecordsNothing(t *testing.T) {
	for _, c := range []struct {
		name   string
		damage func(w *moveWorld, old, cur Env) (repair func())
	}{
		{"the old profile's file", func(w *moveWorld, old, _ Env) func() { return blockRecording(w.t, old) }},
		{"the new profile's file", func(w *moveWorld, _, cur Env) func() { return blockRecording(w.t, cur) }},
		{"an old switch nobody can read", func(w *moveWorld, old, _ Env) func() {
			if err := writeFile(recordingPath(old), []byte("{"), 0o600); err != nil {
				w.t.Fatal(err)
			}

			return func() { _ = os.Remove(recordingPath(old)) }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newMoveWorld(t)
			w.hook("SessionStart", map[string]any{"source": "startup"})
			old := w.env()
			w.use("new")
			cur := w.env()
			repair := c.damage(w, old, cur)
			w.started = nil
			w.hook("SessionStart", map[string]any{"source": "resume"})
			if !strings.Contains(w.lastOut, "this session is not recorded") {
				t.Errorf("the session was not told: %s", w.lastOut)
			}

			w.hook("UserPromptSubmit", map[string]any{"prompt": "lost"})
			if strings.Contains(w.lastOut, "this session is not recorded") {
				t.Error("told twice")
			}

			if _, err := os.Stat(filepath.Join(SpoolDir(cur), w.sid+".jsonl")); !os.IsNotExist(err) {
				t.Errorf("a row was spooled (%v)", err)
			}

			if len(w.started) != 0 {
				t.Errorf("daemons started: %v", w.started)
			}

			repair()
			w.turn("two")
			w.arrives("new", "two-say")
			w.without("new", "lost")
		})
	}
}

// blockRecording makes env's switch impossible to write: a directory holds
// the place of the temporary file.
func blockRecording(t *testing.T, env Env) (repair func()) {
	t.Helper()
	prev := writeFile
	path := recordingPath(env)
	writeFile = func(name string, b []byte, mode os.FileMode) error {
		if strings.HasPrefix(name, path) {
			return os.ErrPermission
		}

		return prev(name, b, mode)
	}

	t.Cleanup(func() { writeFile = prev })
	return func() { writeFile = prev }
}

// A machine with one profile writes nothing more than before.
func TestOneProfileWritesNoPeriods(t *testing.T) {
	profileWorld(t)
	env := Env{DataDir: legacyPaths().Data, Session: "s1"}
	if m, err := takeRecording(env, time.Now); err != nil || m.Moved {
		t.Fatalf("%+v %v", m, err)
	}

	if _, err := os.Stat(recordingPath(env)); !os.IsNotExist(err) {
		t.Fatalf("a switch was written: %v", err)
	}
}

// Two profiles, a session that never changed: it is here, and not away.
func TestASessionThatNeverChangedIsRecordedWhole(t *testing.T) {
	profileWorld(t)
	makeProfile(t, "new", "http://127.0.0.1:1", nil)
	env := Env{DataDir: profile.PathsFor("new").Data, Session: "s1"}
	if m, err := takeRecording(env, time.Now); err != nil || m.Moved {
		t.Fatalf("%+v %v", m, err)
	}

	if r := readRecording(recordingPath(env)); !r.Here || len(r.Away) != 0 || r.offAt(1) {
		t.Fatalf("%+v", r)
	}
}

// Hooks of one session that act for two profiles at the same time: at the
// end one profile holds the recording, and every moment belongs to one.
func TestHooksOfTwoProfilesAtOnceShareNoMoment(t *testing.T) {
	profileWorld(t)
	makeProfile(t, "new", "http://127.0.0.1:1", nil)
	envs := []Env{{DataDir: legacyPaths().Data, Session: "s1"}, {DataDir: profile.PathsFor("new").Data, Session: "s1"}}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			if _, err := takeRecording(envs[i%2], time.Now); err != nil {
				t.Error(err)
			}
		})
	}

	wg.Wait()
	a, b := readRecording(recordingPath(envs[0])), readRecording(recordingPath(envs[1]))
	if a.Here == b.Here {
		t.Fatalf("here: %v and %v", a.Here, b.Here)
	}

	edges := []int64{time.Now().Add(time.Hour).UnixMilli()}
	for _, r := range []Recording{a, b} {
		for _, p := range r.Away {
			edges = append(edges, p[0], p[1], p[1]-1)
		}
	}

	for _, ms := range edges {
		if a.offAt(ms) == b.offAt(ms) {
			t.Fatalf("%d belongs to both or to none\n%+v\n%+v", ms, a, b)
		}
	}
}

// The user's latest switch holds, whichever profile it was given in.
func TestTheLatestSwitchIsFollowed(t *testing.T) {
	for _, c := range []struct {
		name      string
		own, from Recording
		off       bool
		offAt     int64 // a moment that must stay off
	}{
		{"off there, never switched here", Recording{}, Recording{OffSinceMs: 50}, true, 60},
		{"off there earlier, on here later", Recording{Off: [][2]int64{{60, 90}}}, Recording{OffSinceMs: 50}, false, 70},
		{"on there later, off here", Recording{OffSinceMs: 50}, Recording{Off: [][2]int64{{50, 90}}}, false, 60},
		{"off here later", Recording{OffSinceMs: 95}, Recording{Off: [][2]int64{{50, 90}}}, true, 96},
	} {
		c.own.follow(c.from)
		if c.own.Recording() == c.off || !c.own.offAt(c.offAt) {
			t.Errorf("%s: %+v", c.name, c.own)
		}
	}
}

// A row of unknown time is not recorded once the session has been away.
func TestARowOfUnknownTimeIsNotRecordedAfterAChange(t *testing.T) {
	env := Env{DataDir: t.TempDir(), Session: "s1"}
	w := watchRecording(env, "")
	e := event.Event{TSMs: time.Now().UnixMilli(), TimeGuessed: true}
	if w.skip(e) {
		t.Fatal("a session that never changed keeps it")
	}

	if err := writeJSONFile(recordingPath(env), Recording{Here: true, Away: [][2]int64{{0, 5}}}); err != nil {
		t.Fatal(err)
	}

	if !w.skip(e) {
		t.Fatal("it could be from before the change")
	}
}

// A daemon whose session went away first delivers what it has from before,
// however long that takes, and only then stops.
func TestADaemonStopsOnlyWhenItsPartIsDelivered(t *testing.T) {
	prev := awayGrace
	awayGrace = 60 * time.Millisecond
	t.Cleanup(func() { awayGrace = prev })

	env := Env{DataDir: t.TempDir(), Session: "s1"}
	sp := spool.Session{Dir: SpoolDir(env), ID: env.Session}
	if err := sp.Append(event.Event{ID: event.NewID(), Source: event.SourceClaudeCode, Kind: event.KindUserMessage, TSMs: 1}, false); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := stopWhenAway(context.Background(), watchRecording(env, ""), sp)
	defer cancel()
	stopped := func(within time.Duration) bool {
		select {
		case <-ctx.Done():
			return true
		case <-time.After(within):
			return false
		}
	}

	if stopped(300 * time.Millisecond) {
		t.Fatal("stopped while the session is here")
	}

	if err := writeJSONFile(recordingPath(env), Recording{AwaySinceMs: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}

	if stopped(300 * time.Millisecond) {
		t.Fatal("stopped with a row not delivered")
	}

	n, err := fileSize(sp.Path())
	if err != nil {
		t.Fatal(err)
	}

	if err := sp.Ack(n); err != nil {
		t.Fatal(err)
	}

	if !stopped(5 * time.Second) {
		t.Fatal("did not stop after everything was delivered")
	}
}

// `parley record off` and the first hook in another profile at the same
// moment: the switch is read again under the lock, so it does not put back
// what it read before the change.
func TestTheSwitchDoesNotEraseAChange(t *testing.T) {
	profileWorld(t)
	makeProfile(t, "new", "http://127.0.0.1:1", nil)
	env := Env{DataDir: profile.PathsFor("new").Data, Session: "s1"}
	unlock, err := lockRecordMove()
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := SetRecording(env, false, time.UnixMilli(500))
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the switch did not wait for the change (%v)", err)
	case <-time.After(200 * time.Millisecond):
	}

	if err := writeJSONFile(recordingPath(env), Recording{Here: true, Away: [][2]int64{{0, 400}}}); err != nil {
		t.Fatal(err)
	}

	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if r := readRecording(recordingPath(env)); !r.Here || len(r.Away) != 1 || r.OffSinceMs != 500 {
		t.Fatalf("%+v", r)
	}
}

// A parley from before the periods writes the switch without them. The next
// hook finds out again what was the other profile's, from the spools.
func TestAnErasedChangeIsRepaired(t *testing.T) {
	w := newMoveWorld(t)
	w.hook("SessionStart", map[string]any{"source": "startup"})
	w.turn("one")
	w.arrives("legacy", "one-say")
	w.use("new")
	w.hook("PreToolUse", map[string]any{"tool_name": "Read", "tool_use_id": "r1"}) // starts a row here, with its daemon
	w.hook("SessionEnd", map[string]any{"reason": "other"})
	w.until("the new daemon to end", func() bool { return !daemonRunning(w.env(), w.sid) })
	w.record(false)
	w.says("hidden")
	off := readRecording(recordingPath(w.env())).OffSinceMs
	if err := writeJSONFile(recordingPath(w.env()), Recording{Off: [][2]int64{{off, time.Now().UnixMilli()}}}); err != nil {
		t.Fatal(err)
	}

	time.Sleep(3 * time.Millisecond)
	w.says("kept") // after `record on`, before the hook that repairs
	w.turn("two")
	w.arrives("new", "two-say")
	w.arrives("new", "kept-say")
	w.without("new", "one-", "hidden-")
}

// The same for the first profile, on the way back: what the session did in
// the other profile stays that one's.
func TestAnErasedAbsenceIsRepaired(t *testing.T) {
	profileWorld(t)
	makeProfile(t, "new", "http://127.0.0.1:1", nil)
	a, b := Env{DataDir: legacyPaths().Data, Session: "s1"}, Env{DataDir: profile.PathsFor("new").Data, Session: "s1"}
	row := func(env Env, ms int64) {
		t.Helper()
		e := event.Event{ID: event.NewID(), Source: event.SourceClaudeCode, Kind: event.KindUserMessage, TSMs: ms}
		if err := (spool.Session{Dir: SpoolDir(env), ID: "s1"}).Append(e, false); err != nil {
			t.Fatal(err)
		}
	}
	take := func(env Env, ms int64) {
		t.Helper()
		if _, err := takeRecording(env, func() time.Time { return time.UnixMilli(ms) }); err != nil {
			t.Fatal(err)
		}
	}

	take(a, 100)
	row(a, 100)
	take(b, 200)
	row(b, 200)
	take(a, 300)
	take(b, 400)
	if err := writeJSONFile(recordingPath(a), Recording{}); err != nil { // erased while away
		t.Fatal(err)
	}

	take(a, 500)
	ra, rb := readRecording(recordingPath(a)), readRecording(recordingPath(b))
	for ms, inA := range map[int64]bool{50: true, 150: true, 250: false, 350: true, 450: false, 550: true} {
		if ra.offAt(ms) == inA || rb.offAt(ms) != inA {
			t.Errorf("at %d: off in a %v, off in b %v; it is a's: %v\n%+v\n%+v", ms, ra.offAt(ms), rb.offAt(ms), inA, ra, rb)
		}
	}
}

// The other profile's own file says when it had the recording, also when it
// wrote no row then, or its first one late, because the user had turned the
// recording off there.
func TestAnErasedAbsenceIsRepairedFromTheFileNotTheRows(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("a late row %v", late), func(t *testing.T) {
			profileWorld(t)
			makeProfile(t, "new", "http://127.0.0.1:1", nil)
			a, b := Env{DataDir: legacyPaths().Data, Session: "s1"}, Env{DataDir: profile.PathsFor("new").Data, Session: "s1"}
			row := func(env Env, ms int64) {
				t.Helper()
				e := event.Event{ID: event.NewID(), Source: event.SourceClaudeCode, Kind: event.KindUserMessage, TSMs: ms}
				if err := (spool.Session{Dir: SpoolDir(env), ID: "s1"}).Append(e, false); err != nil {
					t.Fatal(err)
				}
			}
			take := func(env Env, ms int64) {
				t.Helper()
				if _, err := takeRecording(env, func() time.Time { return time.UnixMilli(ms) }); err != nil {
					t.Fatal(err)
				}
			}
			record := func(env Env, on bool, ms int64) {
				t.Helper()
				if _, err := SetRecording(env, on, time.UnixMilli(ms)); err != nil {
					t.Fatal(err)
				}
			}

			take(a, 100)
			row(a, 100)
			record(b, false, 190)
			take(b, 200)
			record(b, true, 290)
			if late {
				row(b, 292)
			}

			take(a, 300)
			if err := writeJSONFile(recordingPath(a), Recording{Off: [][2]int64{{310, 320}}}); err != nil { // an older parley's off and on
				t.Fatal(err)
			}

			take(a, 330)
			ra, rb := readRecording(recordingPath(a)), readRecording(recordingPath(b))
			for ms, want := range map[int64][2]bool{150: {true, false}, 250: {false, false}, 295: {false, true}, 305: {true, false}, 315: {false, false}, 325: {true, false}, 340: {true, false}} {
				if got := [2]bool{!ra.offAt(ms), !rb.offAt(ms)}; got != want {
					t.Errorf("at %d: recorded in a and b %v, want %v\n%+v\n%+v", ms, got, want, ra, rb)
				}
			}
		})
	}
}

// A profile that only has the user's switch never held the recording: its
// file takes nothing from this one.
func TestASwitchAloneIsNoPeriod(t *testing.T) {
	profileWorld(t)
	makeProfile(t, "new", "http://127.0.0.1:1", nil)
	a, b := Env{DataDir: legacyPaths().Data, Session: "s1"}, Env{DataDir: profile.PathsFor("new").Data, Session: "s1"}
	e := event.Event{ID: event.NewID(), Source: event.SourceClaudeCode, Kind: event.KindUserMessage, TSMs: 100}
	if err := (spool.Session{Dir: SpoolDir(a), ID: "s1"}).Append(e, false); err != nil {
		t.Fatal(err)
	}

	if err := writeJSONFile(recordingPath(b), Recording{Off: [][2]int64{{110, 120}}}); err != nil {
		t.Fatal(err)
	}

	if _, err := takeRecording(a, func() time.Time { return time.UnixMilli(300) }); err != nil {
		t.Fatal(err)
	}

	if r := readRecording(recordingPath(a)); r.offAt(50) || r.offAt(200) || r.offAt(400) {
		t.Fatalf("%+v", r)
	}
}

// The switch and the hooks of two profiles at once: the change is not lost,
// and no moment is recorded in both.
func TestTheSwitchAndTwoProfilesAtOnce(t *testing.T) {
	profileWorld(t)
	makeProfile(t, "new", "http://127.0.0.1:1", nil)
	envs := []Env{{DataDir: legacyPaths().Data, Session: "s1"}, {DataDir: profile.PathsFor("new").Data, Session: "s1"}}
	var wg sync.WaitGroup
	for i := range 60 {
		wg.Go(func() {
			var err error
			if i%3 == 0 {
				_, err = SetRecording(envs[i%2], i%4 == 0, time.Now())
			} else {
				_, err = takeRecording(envs[i%2], time.Now)
			}

			if err != nil {
				t.Error(err)
			}
		})
	}

	wg.Wait()
	if _, err := takeRecording(envs[1], time.Now); err != nil {
		t.Fatal(err)
	}

	a, b := readRecording(recordingPath(envs[0])), readRecording(recordingPath(envs[1]))
	moments := []int64{time.Now().Add(time.Hour).UnixMilli()}
	for _, r := range []Recording{a, b} {
		for _, p := range r.Away {
			moments = append(moments, p[0], p[1], p[1]-1)
		}
	}

	for _, ms := range moments {
		if !a.offAt(ms) && !b.offAt(ms) {
			t.Fatalf("%d is recorded in both\n%+v\n%+v", ms, a, b)
		}
	}
}

// Two spools from a parley before the periods, which recorded the session in
// both: the first hook of this one splits them where the second spool begins.
func TestASessionRecordedTwiceIsSplitWhereTheSecondBegins(t *testing.T) {
	for _, c := range []struct {
		name          string
		first, second int64 // of the profile that takes it, of the other one
		ours          map[int64]bool
	}{
		{"the later profile takes it", 200, 100, map[int64]bool{150: false, 250: true, 350: true}},
		{"the earlier profile takes it", 100, 200, map[int64]bool{150: true, 250: false, 350: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			profileWorld(t)
			makeProfile(t, "new", "http://127.0.0.1:1", nil)
			mine, other := Env{DataDir: legacyPaths().Data, Session: "s1"}, Env{DataDir: profile.PathsFor("new").Data, Session: "s1"}
			for env, ms := range map[string]int64{mine.DataDir: c.first, other.DataDir: c.second} {
				e := event.Event{ID: event.NewID(), Source: event.SourceClaudeCode, Kind: event.KindUserMessage, TSMs: ms}
				if err := (spool.Session{Dir: SpoolDir(Env{DataDir: env}), ID: "s1"}).Append(e, false); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := takeRecording(mine, func() time.Time { return time.UnixMilli(300) }); err != nil {
				t.Fatal(err)
			}

			r := readRecording(recordingPath(mine))
			for ms, ours := range c.ours {
				if r.offAt(ms) == ours {
					t.Errorf("at %d: off %v\n%+v", ms, r.offAt(ms), r)
				}
			}
		})
	}
}

func TestPeriodsAreJoined(t *testing.T) {
	got := joinPeriods([][2]int64{{5, 9}, {0, 3}, {3, 4}, {7, 12}, {20, 20}})
	if want := [][2]int64{{0, 4}, {5, 12}}; !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}
