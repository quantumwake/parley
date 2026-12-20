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

	if _, _, err := scope.SetProjectRecord(private, false); err != nil {
		t.Fatal(err)
	}

	env = Env{Self: filepath.Join(tmp, "parley"), DataDir: filepath.Join(tmp, "data"), IdentityPath: filepath.Join(tmp, "no-identity")}
	return env, private, open, started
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

	if r, _ := SessionRecording(of("new")); r.Recording() || !r.offAt(time.Now().Add(-time.Hour).UnixMilli()) || !strings.Contains(r.WhyOff(), filepath.Join(private, scope.RecordFile)) {
		t.Errorf("the switch: %+v", r)
	}

	if hook("new", open) != 0 {
		t.Error("the session moved to another project, and what it read in the first one is recorded")
	}

	if hook("beside", open) != 1 || *started == 0 {
		t.Error("a session of another project is not recorded")
	}

	// A session that was recorded keeps what it has, and stops here.
	before := time.Now().UnixMilli()
	time.Sleep(2 * time.Millisecond)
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
	if _, _, err := scope.SetProjectRecord(private, true); err != nil {
		t.Fatal(err)
	}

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
	if err := FollowProjectRecording(env, private); err != nil {
		t.Fatal(err)
	}

	if changed, err := SetRecording(env, false, time.Now()); changed || err != nil {
		t.Errorf("already off: %v, %v", changed, err)
	}

	if _, _, err := scope.SetProjectRecord(private, true); err != nil {
		t.Fatal(err)
	}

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
	if err := FollowProjectRecording(env, private); err != nil {
		t.Fatal(err)
	}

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
	if _, _, err := scope.SetProjectRecord(private, false); err != nil {
		t.Fatal(err)
	}

	env := s.env
	env.Session = s.id
	s.say("u1", "before the first hook")
	if err := FollowProjectRecording(env, private); err != nil {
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
	r.follow(Recording{OffSinceMs: 5, Rule: "/p/.parley-record"})
	if r.Recording() || r.Rule != "/p/.parley-record" || r.Chosen {
		t.Errorf("%+v", r)
	}

	r.follow(Recording{Off: [][2]int64{{5, 9}}, Chosen: true})
	if !r.Recording() || r.Rule != "" || !r.Chosen {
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

	if err := FollowProjectRecording(env, private); err != nil {
		t.Fatal(err)
	}

	if _, _, err := scope.SetProjectRecord(private, true); err != nil {
		t.Fatal(err)
	}

	if err := FollowProjectRecording(env, private); err != nil {
		t.Fatal(err)
	}

	if r, _ := SessionRecording(env); r.OffSinceMs != 5 {
		t.Errorf("%+v", r)
	}
}
