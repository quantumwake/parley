package plugin

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/capture"
	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/scope"
)

// projectWorld is a machine with two projects. Nothing starts a daemon; the
// starts are counted.
func projectWorld(t *testing.T) (env Env, private, open string, started *int) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("PARLEY_HOME", filepath.Join(tmp, "home"))
	t.Setenv("STATEFS_AI_STORE", "file:"+filepath.Join(tmp, "store"))
	started = new(int)
	prev := daemonSpawn
	daemonSpawn = func(Env, Input) error { *started++; return nil }
	t.Cleanup(func() { daemonSpawn = prev })

	private, open = filepath.Join(tmp, "private"), filepath.Join(tmp, "open")
	for _, d := range []string{private, open} {
		if err := os.MkdirAll(filepath.Join(d, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	setProject(t, private, false)
	env = Env{Self: filepath.Join(tmp, "parley"), DataDir: filepath.Join(tmp, "data"), IdentityPath: filepath.Join(tmp, "no-identity")}
	return env, private, open, started
}

func setProject(t *testing.T, dir string, on bool) {
	t.Helper()
	if _, _, err := scope.SetProjectRecord(dir, on, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func spooled(env Env, session string) int {
	b, _ := os.ReadFile(filepath.Join(env.DataDir, "spool", session+".jsonl"))
	return strings.Count(string(b), "\n")
}

func TestAProjectWhoseSessionsAreNotRecorded(t *testing.T) {
	env, private, open, started := projectWorld(t)
	n := 0
	hook := func(session, dir string) int {
		t.Helper()
		n++
		before := spooled(env, session)
		run(t, env, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": session, "cwd": dir, "prompt": "p", "transcript_path": filepath.Join(env.DataDir, "t.jsonl")})
		return spooled(env, session) - before
	}
	of := func(session string) Env { e := env; e.Session = session; return e }

	if hook("new", private) != 0 || *started != 0 {
		t.Errorf("a new session in the project: %d rows, %d daemons", spooled(env, "new"), *started)
	}

	if r, _ := SessionRecording(of("new")); r.Recording() || !r.offAt(time.Now().Add(-time.Hour).UnixMilli()) || !strings.Contains(r.WhyOff(), scope.RecordRule(private).Project) {
		t.Errorf("the switch: %+v", r)
	}

	if hook("new", open) != 0 {
		t.Error("the session moved to another project, and what it read in the first one is recorded")
	}

	if hook("beside", open) != 1 || *started == 0 {
		t.Error("a session of another project is not recorded")
	}

	// A session that was recorded keeps what it has, and stops here.
	before := lastRowMs(of("beside"))
	for time.Now().UnixMilli() <= before { // the switch is after the row, not in its millisecond
		time.Sleep(time.Millisecond)
	}

	if hook("beside", private) != 0 {
		t.Error("an open session goes on in the project")
	}

	if r, _ := SessionRecording(of("beside")); r.offAt(before) || !r.offAt(time.Now().UnixMilli()) {
		t.Errorf("what was recorded before: %+v", r)
	}

	// What the user says in the session wins, both ways.
	if _, err := SetRecording(of("new"), true, time.Now()); err != nil || hook("new", private) != 1 {
		t.Errorf("parley record on in the session: %v, %d rows", err, spooled(env, "new"))
	}

	if _, err := SetRecording(of("mine"), false, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Without the rule, only the project's "off" goes.
	setProject(t, private, true)

	if hook("beside", open) != 1 || hook("mine", private) != 0 {
		t.Errorf("after record on --project: %d rows beside, %d of the one that the user turned off", spooled(env, "beside"), spooled(env, "mine"))
	}

	if r, _ := SessionRecording(of("beside")); !r.Recording() || r.Rule != "" || len(r.Off) != 1 {
		t.Errorf("the switch after the rule is gone: %+v", r)
	}
}

// Off by the project and then by the user: it stays off without the rule.
func TestTheUsersOffOutlivesTheProjects(t *testing.T) {
	env, private, _, _ := projectWorld(t)
	env.Session = "s"
	if err := followProjectRecording(env, []string{private}, time.Now()); err != nil {
		t.Fatal(err)
	}

	if changed, err := SetRecording(env, false, time.Now()); changed || err != nil {
		t.Errorf("already off: %v, %v", changed, err)
	}

	setProject(t, private, true)

	if r, _ := RecordingIn(env, private); r.Recording() || !strings.Contains(r.WhyOff(), "in this session") {
		t.Errorf("%+v", r)
	}
}

// A switch that cannot be read records nothing.
func TestABrokenSwitchInAProjectRecordsNothing(t *testing.T) {
	env, private, _, _ := projectWorld(t)
	env.Session = "s"
	path := recordingPath(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	run(t, env, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "s", "cwd": private, "prompt": "p"})
	if n := spooled(env, "s"); n != 0 {
		t.Errorf("%d rows", n)
	}
}

// /parley-enable records the session; when its rule is cleared, the project
// decides again.
func TestTheSessionRuleAndTheProjectsRecording(t *testing.T) {
	env, private, _, _ := projectWorld(t)
	env.Session = "s"
	if err := followProjectRecording(env, []string{private}, time.Now()); err != nil {
		t.Fatal(err)
	}

	t.Chdir(private)
	if _, err := SetSessionScope(env, private, true, time.Now()); err != nil {
		t.Fatal(err)
	}

	if r, _ := RecordingIn(env, private); !r.Recording() {
		t.Errorf("enabled in the session: %+v", r)
	}

	if _, err := ClearSessionScope(env, private, time.Now()); err != nil {
		t.Fatal(err)
	}

	if r, _ := SessionRecording(env); r.Recording() || r.Rule == "" {
		t.Errorf("cleared: %+v", r)
	}
}

// The daemon records none of the transcript, also when it reads all of it
// later, and the session still posts and reads.
func TestAProjectNotRecordedStillHasItsChannels(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := newSession(t)
	private := t.TempDir()
	t.Setenv("PARLEY_HOME", t.TempDir())
	setProject(t, private, false)

	env := s.env
	env.Session = s.id
	s.say("u1", "before the first hook")
	if err := followProjectRecording(env, []string{private}, time.Now()); err != nil {
		t.Fatal(err)
	}

	s.say("u2", "private")
	time.Sleep(5 * time.Millisecond)
	if _, err := SetRecording(env, true, time.Now()); err != nil {
		t.Fatal(err)
	}

	time.Sleep(5 * time.Millisecond)
	s.hook(capture.HookInput{HookEventName: "UserPromptSubmit", Prompt: "go"})
	s.say("u3", "after")
	done := s.daemon(ctx)
	s.delivered(ctx, `"after"`)
	s.hook(capture.HookInput{HookEventName: "SessionEnd", Reason: "other"})
	wait(t, ctx, done, "the daemon")
	for _, r := range s.rows(ctx) {
		if strings.Contains(string(r.Content), "private") || strings.Contains(string(r.Content), "before the first") {
			t.Errorf("recorded %s", r.Content)
		}
	}
}

func TestPostAndReadWhereNothingIsRecorded(t *testing.T) {
	env, private, _, _ := projectWorld(t)
	ctx := context.Background()
	env.Session = "s"
	run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s", "cwd": private, "source": "startup"})
	var out bytes.Buffer
	if err := CreateShared(ctx, env, "room", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if err := Post(ctx, env, "room", "comment", "hello from here", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := Read(ctx, env, "room", 0, true, 0, &out); err != nil || !strings.Contains(out.String(), "hello from here") {
		t.Errorf("read: %v\n%s", err, out.String())
	}

	if n := spooled(env, "s"); n != 0 {
		t.Errorf("%d rows of the session are recorded", n)
	}
}

// A session that starts to act for another profile takes the project's "off"
// with it, and who said it.
func TestTheProjectsOffMovesWithTheSession(t *testing.T) {
	var r Recording
	r.follow(Recording{OffSinceMs: 5, Rule: "/p"})
	if r.Recording() || r.Rule != "/p" || len(r.Allowed) != 0 {
		t.Errorf("%+v", r)
	}

	r.follow(Recording{Off: [][2]int64{{5, 9}}, Allowed: map[string]int64{"/p": 9}})
	if !r.Recording() || r.Rule != "" || r.Allowed["/p"] != 9 {
		t.Errorf("then on in the session: %+v", r)
	}
}

// An older parley wrote "off" with no word on who said it. It was the user: a
// project's rule that comes and goes does not turn the recording on.
func TestAnOffFromAnOlderParleyIsTheUsers(t *testing.T) {
	env, private, _, _ := projectWorld(t)
	env.Session = "s"
	path := recordingPath(env)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(`{"off_since_ms":5}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if r, _ := SessionRecording(env); r.OffSinceMs != 5 {
		t.Fatalf("the file is not read: %+v", r)
	}

	if err := followProjectRecording(env, []string{private}, time.Now()); err != nil {
		t.Fatal(err)
	}

	setProject(t, private, true)

	if err := followProjectRecording(env, []string{private}, time.Now()); err != nil {
		t.Fatal(err)
	}

	if r, _ := SessionRecording(env); r.OffSinceMs != 5 {
		t.Errorf("%+v", r)
	}
}

// Only the rule that the user overruled lets the session go on: not one that it
// meets later, and not the same one made again.
func TestOnInTheSessionAnswersOneRule(t *testing.T) {
	env, private, open, _ := projectWorld(t)
	env.Session = "s"
	on := func(dir string) bool {
		t.Helper()
		if err := followProjectRecording(env, []string{dir}, time.Now()); err != nil {
			t.Fatal(err)
		}

		r, _ := SessionRecording(env)
		return r.Recording()
	}
	say := func(on bool) {
		t.Helper()
		if _, err := SetRecording(env, on, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	if !on(open) {
		t.Fatal("off in the open project")
	}

	say(false)
	say(true)
	if on(private) {
		t.Error("an `on` from before holds in a project that is not recorded")
	}

	say(true)
	if !on(private) {
		t.Error("`on` in the project does not hold")
	}

	setProject(t, private, true)
	time.Sleep(2 * time.Millisecond)
	setProject(t, private, false)
	if on(private) {
		t.Error("`on` holds over a rule that was made after it")
	}
}

// `parley record off --project` in a session that said `on` before: the last
// word holds, also when the project was on the list already.
func TestTheProjectSaidAgainInTheSession(t *testing.T) {
	env, private, _, _ := projectWorld(t)
	env.Session = "s"
	if err := followProjectRecording(env, []string{private}, time.Now()); err != nil {
		t.Fatal(err)
	}

	if _, err := SetRecording(env, true, time.Now()); err != nil {
		t.Fatal(err)
	}

	if _, _, err := SetProjectRecording(env, private, false, time.Now()); err != nil {
		t.Fatal(err)
	}

	if r, _ := SessionRecording(env); r.Recording() {
		t.Errorf("%+v", r)
	}
}

// A hook that names no directory, no session, or only the open folders.
func TestHooksThatSayLess(t *testing.T) {
	env, private, open, started := projectWorld(t)
	t.Chdir(open)
	run(t, env, map[string]any{"hook_event_name": "beforeSubmitPrompt", "conversation_id": "c1", "workspace_roots": []string{private}, "prompt": "p"})
	run(t, env, map[string]any{"hook_event_name": "beforeSubmitPrompt", "conversation_id": "c2", "workspace_roots": []string{open, private}, "prompt": "p"})
	run(t, env, map[string]any{"hook_event_name": "preToolUse", "conversation_id": "c3", "workspace_roots": []string{private}, "cwd": open, "tool_name": "Read"})
	if n := spooled(env, "c1") + spooled(env, "c2") + spooled(env, "c3"); n != 0 || *started != 0 {
		t.Errorf("%d rows, %d daemons", n, *started)
	}

	run(t, env, map[string]any{"hook_event_name": "beforeSubmitPrompt", "conversation_id": "c4", "workspace_roots": []string{open}, "prompt": "p"})
	if spooled(env, "c4") != 1 {
		t.Error("a session of another project is not recorded")
	}

	run(t, env, map[string]any{"hook_event_name": "UserPromptSubmit", "cwd": private, "prompt": "p"})
	if n := spooled(env, ""); n != 0 {
		t.Errorf("%d rows of a hook with no session", n)
	}
}

// Nobody can take the lock: the session is not recorded.
func TestARuleThatCannotBeWrittenRecordsNothing(t *testing.T) {
	env, private, open, _ := projectWorld(t)
	prompt := func(dir string) {
		run(t, env, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "s", "cwd": dir, "prompt": "p"})
	}

	prompt(open)
	unlock, err := lockRecordMove()
	if err != nil {
		t.Fatal(err)
	}

	defer unlock()
	prompt(private)
	if n := spooled(env, "s"); n != 1 {
		t.Errorf("%d rows, want the one from before", n)
	}
}

// What the agent writes between `record off --project` in another terminal and
// the session's next hook is not recorded either.
func TestTheDaemonFollowsTheRuleAtOnce(t *testing.T) {
	env, private, open, _ := projectWorld(t)
	env.Session = "s"
	since := scope.RecordRule(private).SinceMs
	row := func(ms int64) event.Event { return event.Event{TSMs: ms} }
	w := watchRecording(env, private)
	if w.skip(row(since-1)) || !w.skip(row(since)) {
		t.Error("the daemon does not stop at the rule's time")
	}

	if watchRecording(env, open).skip(row(since)) {
		t.Error("the daemon of another project stops")
	}

	// Once the user allows this session, the daemon goes on.
	if err := followProjectRecording(env, []string{private}, time.UnixMilli(since)); err != nil {
		t.Fatal(err)
	}

	if _, err := SetRecording(env, true, time.UnixMilli(since+5)); err != nil {
		t.Fatal(err)
	}

	if w.skip(row(since+6)) || !w.skip(row(since+1)) {
		t.Error("after `parley record on` in the session")
	}
}

// The session learns at its start if it is recorded.
func TestTheSessionIsToldThatItIsNotRecorded(t *testing.T) {
	dir := enroll.NewFakeDirectory()
	defer dir.Close()
	env, private, open, _ := projectWorld(t)
	env.EnrollURL = dir.EnrollURL("laptop-agent")
	told := func(session, cwd string) string {
		e := env
		e.Session = session
		text, _ := run(t, e, map[string]any{"hook_event_name": "SessionStart", "session_id": session, "cwd": cwd, "source": "startup"}).HookSpecificOutput["additionalContext"].(string)
		return text
	}

	// The first start enrolls this machine, the second one finds it enrolled.
	for range 2 {
		if got := told("a", private); !strings.Contains(got, "it is not being recorded (`parley record off --project` in ") {
			t.Errorf("in the project: %s", got)
		}
	}

	if got := told("b", open); !strings.Contains(got, "it is being recorded") {
		t.Errorf("elsewhere: %s", got)
	}
}

// `on` in one project that is not recorded says nothing about another one.
func TestOnInTheSessionIsForThatProject(t *testing.T) {
	env, private, open, _ := projectWorld(t)
	setProject(t, open, false)
	env.Session = "s"
	if err := followProjectRecording(env, []string{private}, time.Now()); err != nil {
		t.Fatal(err)
	}

	if _, err := SetRecording(env, true, time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	for dir, want := range map[string]bool{private: true, open: false} {
		if r, _ := RecordingIn(env, dir); r.Recording() != want {
			t.Errorf("%s: recording %v", dir, r.Recording())
		}
	}
}

// With no agent session there is no switch to change, only the list.
func TestTheProjectsRuleWithoutASession(t *testing.T) {
	env, _, open, _ := projectWorld(t)
	viewer := env
	if viewer.Session = derivedSession(); !isViewer(viewer) {
		t.Fatalf("%q is no viewer", viewer.Session)
	}

	for _, e := range []Env{env, viewer} {
		if _, changed, err := SetProjectRecording(e, open, false, time.Now()); err != nil || !changed {
			t.Errorf("%v %v", changed, err)
		}

		if _, err := os.Stat(recordingPath(e)); !os.IsNotExist(err) {
			t.Errorf("a switch is written for session %q", e.Session)
		}

		setProject(t, open, true)
	}
}

// What the agent wrote between the rule and the session's next hook stays out,
// also after the rule is gone and a new daemon reads the transcript again.
func TestTheGapBeforeTheNextHookStaysOut(t *testing.T) {
	env, private, open, _ := projectWorld(t)
	env.Session = "s"
	hook := func(dir string) {
		t.Helper()
		run(t, env, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "s", "cwd": dir, "prompt": "p"})
		time.Sleep(3 * time.Millisecond)
	}

	setProject(t, private, true)
	hook(private)
	before := time.Now().UnixMilli()
	time.Sleep(3 * time.Millisecond)
	setProject(t, private, false)
	time.Sleep(3 * time.Millisecond)
	gap := time.Now().UnixMilli()
	time.Sleep(3 * time.Millisecond)
	hook(private)
	setProject(t, private, true)
	hook(private)
	w := watchRecording(env, private)
	if w.skip(event.Event{TSMs: before}) || !w.skip(event.Event{TSMs: gap}) || w.skip(event.Event{TSMs: time.Now().UnixMilli()}) {
		r, _ := SessionRecording(env)
		t.Errorf("before %d, gap %d: %+v", before, gap, r)
	}

	// A session that comes in from another project keeps its work there.
	setProject(t, private, false)
	time.Sleep(3 * time.Millisecond)
	env.Session = "t"
	run(t, env, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "t", "cwd": open, "prompt": "p"})
	there := time.Now().UnixMilli()
	time.Sleep(3 * time.Millisecond)
	run(t, env, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "t", "cwd": private, "prompt": "p"})
	if r, _ := SessionRecording(env); r.Recording() || r.offAt(lastRowMs(env)) {
		t.Errorf("a row of the other project, at about %d, is in the time that is off: %+v", there, r)
	}
}

// `on` answers everything that keeps the session off, where it is now and where
// it was, and an inner project that is put on the list later holds again.
func TestOnAnswersEachProject(t *testing.T) {
	env, private, open, _ := projectWorld(t)
	setProject(t, open, false)
	env.Session = "s"
	follow := func(dirs ...string) bool {
		t.Helper()
		if err := followProjectRecording(env, dirs, time.Now()); err != nil {
			t.Fatal(err)
		}

		r, _ := SessionRecording(env)
		return r.Recording()
	}

	follow(private)
	t.Chdir(open) // it moved
	if _, err := SetRecording(env, true, time.Now()); err != nil {
		t.Fatal(err)
	}

	if !follow(private, open) {
		t.Error("one `on` does not answer both projects")
	}

	inner := filepath.Join(private, "inner")
	if err := os.MkdirAll(filepath.Join(inner, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	time.Sleep(3 * time.Millisecond)
	setProject(t, inner, false)
	if follow(inner) {
		t.Error("the older `on` holds over the inner project's own entry")
	}
}

// With a list that nobody can read, `on` does not say that it worked.
func TestOnWithAListThatCannotBeRead(t *testing.T) {
	env, _, open, _ := projectWorld(t)
	env.Session = "s"
	if err := os.WriteFile(scope.RecordList(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := SetRecording(env, true, time.Now()); err == nil || !strings.Contains(err.Error(), scope.RecordList()) {
		t.Errorf("on: %v", err)
	}

	run(t, env, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "s", "cwd": open, "prompt": "p"})
	if spooled(env, "s") != 0 {
		t.Error("recorded")
	}
}

// An old rule does not reach back over the time when the user had the recording
// on.
func TestARuleStartsAfterTheLastOff(t *testing.T) {
	env, _, open, _ := projectWorld(t)
	env.Session = "s"
	projects, _, err := scope.SetProjectRecord(open, false, time.UnixMilli(5))
	if err != nil {
		t.Fatal(err)
	}

	if got := (Recording{Off: [][2]int64{{20, 30}}}).offFrom(env, projects[0], 100); got != 30 {
		t.Errorf("off from %d, want 30", got)
	}
}
