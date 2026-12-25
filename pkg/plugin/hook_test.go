package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

func run(t *testing.T, env Env, in map[string]any) Output {
	t.Helper()
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json")) // never the user's real config
	b, _ := json.Marshal(in)
	var out bytes.Buffer
	if err := Handle(context.Background(), env, bytes.NewReader(b), &out); err != nil {
		t.Fatal(err)
	}

	var o Output
	if err := json.Unmarshal(out.Bytes(), &o); err != nil {
		t.Fatalf("stdout is not JSON: %s", out.String())
	}

	return o
}

func TestSessionStartAutoEnrolls(t *testing.T) {
	dir := enroll.NewFakeDirectory()
	defer dir.Close()
	tmp := t.TempDir()
	env := Env{EnrollURL: dir.EnrollURL("laptop-agent"), IdentityPath: filepath.Join(tmp, "identity"), DataDir: tmp}

	o := run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": "/repo"})
	if !strings.Contains(o.AdditionalContext, `enrolled this machine as "laptop-agent"`) || !strings.Contains(o.AdditionalContext, "verified the token exchange") {
		t.Fatalf("context: %s", o.AdditionalContext)
	}

	if o.HookSpecificOutput["hookEventName"] != "SessionStart" {
		t.Fatalf("hookSpecificOutput: %v", o.HookSpecificOutput)
	}

	// Second start: already enrolled, no token needed; the directory is known.
	env.EnrollURL = ""
	env.Directory = dir.URL()
	o = run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s2"})
	if !strings.Contains(o.AdditionalContext, `enrolled as "laptop-agent"`) || !strings.Contains(o.AdditionalContext, "list|join|post|read") {
		t.Fatalf("second start: %s", o.AdditionalContext)
	}

	log, _ := os.ReadFile(filepath.Join(tmp, "hooks.log"))
	if strings.Count(string(log), "SessionStart") != 2 {
		t.Fatalf("hooks.log should hold two SessionStart lines:\n%s", log)
	}
}

func TestSessionStartWithoutEnrollmentAsksTheUser(t *testing.T) {
	tmp := t.TempDir()
	o := run(t, Env{IdentityPath: filepath.Join(tmp, "identity"), DataDir: tmp}, map[string]any{"hook_event_name": "SessionStart"})
	if !strings.Contains(o.AdditionalContext, "not enrolled") || !strings.Contains(o.AdditionalContext, "parley enroll") {
		t.Fatalf("context: %s", o.AdditionalContext)
	}
}

func TestCodexHookContext(t *testing.T) {
	for _, tc := range []struct {
		event string
		input string
		want  string
	}{
		{"SessionStart", `{"hook_event_name":"SessionStart","session_id":"s1","source":"startup","transcript_path":"/tmp/rollout-s1.jsonl"}`, "parley enroll"},
		{"UserPromptSubmit", `{"hook_event_name":"UserPromptSubmit","session_id":"s1","turn_id":"t1","prompt":"hello"}`, "review requested"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			tmp := profileWorld(t)
			env := Env{IdentityPath: filepath.Join(tmp, "identity"), DataDir: tmp, Session: "s1", HookEvent: tc.event}
			if tc.event == "UserPromptSubmit" {
				t.Setenv("STATEFS_AI_STORE", "file:"+t.TempDir())
				if err := saveSub(env, Subscription{Name: "reviews", ID: "reviews", Mode: "full"}); err != nil {
					t.Fatal(err)
				}
				spoolContext(env, []string{tc.want})
			}

			var buf bytes.Buffer
			if err := Handle(context.Background(), env, strings.NewReader(tc.input), &buf); err != nil {
				t.Fatal(err)
			}
			var got struct {
				Output struct {
					Event   string `json:"hookEventName"`
					Context string `json:"additionalContext"`
				} `json:"hookSpecificOutput"`
			}
			dec := json.NewDecoder(&buf)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&got); err != nil {
				t.Fatalf("invalid Codex hook output: %v", err)
			}
			if got.Output.Event != tc.event || !strings.Contains(got.Output.Context, tc.want) {
				t.Fatalf("unexpected hookSpecificOutput: %+v", got.Output)
			}
		})
	}
}

func TestRejectedTokenIsReported(t *testing.T) {
	dir := enroll.NewFakeDirectory()
	defer dir.Close()
	tmp := t.TempDir()
	env := Env{EnrollURL: dir.URL() + "/enroll?token=en_bogus", IdentityPath: filepath.Join(tmp, "identity"), DataDir: tmp}
	o := run(t, env, map[string]any{"hook_event_name": "SessionStart"})
	if !strings.Contains(o.AdditionalContext, "rejected") {
		t.Fatalf("context: %s", o.AdditionalContext)
	}
}

func TestOtherHooksAreLoggedQuietly(t *testing.T) {
	tmp := t.TempDir()
	o := run(t, Env{IdentityPath: filepath.Join(tmp, "identity"), DataDir: tmp},
		map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_use_id": "toolu_1"})
	if o.AdditionalContext != "" {
		t.Fatalf("PostToolUse must not inject context: %s", o.AdditionalContext)
	}

	log, _ := os.ReadFile(filepath.Join(tmp, "hooks.log"))
	if !strings.Contains(string(log), `"tool":"Bash"`) {
		t.Fatalf("hooks.log: %s", log)
	}
}

func TestAntigravityPreToolUseAllows(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(tmp, "config.json"))
	in := []byte(`{"toolCall":{"name":"run_command","args":{"CommandLine":"ls"}},"conversationId":"c1","workspacePaths":["/w"]}`)
	var out bytes.Buffer
	env := Env{IdentityPath: filepath.Join(tmp, "identity"), DataDir: tmp, HookEvent: "PreToolUse"}
	if err := Handle(context.Background(), env, bytes.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["decision"] != "allow" {
		t.Fatalf("stdout=%s", out.String())
	}
}

func TestUserPromptSubmitHookTimeoutCoversInject(t *testing.T) {
	b, err := os.ReadFile("../../hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}

	var spec struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Timeout int `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"UserPromptSubmit", "Stop"} {
		got := 0
		for _, g := range spec.Hooks[name] {
			for _, h := range g.Hooks {
				if h.Timeout > got {
					got = h.Timeout
				}
			}
		}

		if got < 30 {
			t.Fatalf("%s hook timeout is %ds; Claude kills at that and discards output (need >= 30, inject budget %s)", name, got, promptInjectBudget)
		}

		if time.Duration(got)*time.Second <= promptInjectBudget {
			t.Fatalf("%s timeout %ds must exceed inject budget %s", name, got, promptInjectBudget)
		}
	}
}

// Cursor installs two hook commands for one event: the Claude Code plugin and
// ~/.cursor/hooks.json. Both invoke parley hook with the same payload.
func TestOneCursorEventRecordsOnceWhenBothHookPathsFire(t *testing.T) {
	tmp := t.TempDir()
	env := Env{DataDir: tmp}
	payload := map[string]any{
		"conversation_id": "cursor-1",
		"hook_event_name": "preToolUse",
		"cursor_version":  "1.7.2",
		"tool_name":       "Read",
		"tool_input":      map[string]any{},
		"tool_use_id":     "call-1",
		"cwd":             "/repo",
	}
	run(t, env, payload)
	run(t, env, payload)
	if n := spoolLines(t, tmp, "cursor-1"); n != 1 {
		t.Fatalf("both paths recorded %d rows", n)
	}

	payload["tool_use_id"] = "call-2"
	run(t, env, payload)
	if n := spoolLines(t, tmp, "cursor-1"); n != 2 {
		t.Fatalf("a different tool call recorded %d rows", n)
	}

	dir := filepath.Join(sessionsDir(env), "cursor-1", "hook-once")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		t.Fatal(err)
	}
	old := time.Now().Add(-hookOnceWindow - time.Second)
	for _, ent := range entries {
		if err := os.Chtimes(filepath.Join(dir, ent.Name()), old, old); err != nil {
			t.Fatal(err)
		}
	}
	run(t, env, payload)
	if n := spoolLines(t, tmp, "cursor-1"); n != 3 {
		t.Fatalf("after the window: %d rows", n)
	}
}

// Grok can run Claude's hooks and ~/.grok/hooks/parley.json for one event.
// Both invoke parley hook with the same payload.
func TestOneGrokEventRecordsOnceWhenBothHookPathsFire(t *testing.T) {
	tmp := t.TempDir()
	env := Env{DataDir: tmp}
	payload := map[string]any{
		"hookEventName":   "pre_tool_use",
		"hook_event_name": "PreToolUse",
		"sessionId":       "grok-1",
		"cwd":             "/repo",
		"toolName":        "run_terminal_command",
		"toolUseId":       "call-1",
		"toolInput":       map[string]any{"command": "go test"},
	}
	run(t, env, payload)
	run(t, env, payload)
	if n := spoolLines(t, tmp, "grok-1"); n != 1 {
		t.Fatalf("both paths recorded %d rows", n)
	}

	payload["toolUseId"] = "call-2"
	run(t, env, payload)
	if n := spoolLines(t, tmp, "grok-1"); n != 2 {
		t.Fatalf("a different tool call recorded %d rows", n)
	}
}

func TestHookOnceSweepsMarkersOlderThanTheWindow(t *testing.T) {
	tmp := t.TempDir()
	env := Env{DataDir: tmp}
	dir := filepath.Join(sessionsDir(env), "cursor-1", "hook-once")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-hookOnceWindow - time.Second)
	for _, name := range []string{"old-a", "old-b"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	young := filepath.Join(dir, "young")
	if err := os.WriteFile(young, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	run(t, env, map[string]any{
		"conversation_id": "cursor-1",
		"hook_event_name": "preToolUse",
		"cursor_version":  "1.7.2",
		"tool_name":       "Read",
		"tool_input":      map[string]any{},
		"tool_use_id":     "call-1",
		"cwd":             "/repo",
	})

	for _, name := range []string{"old-a", "old-b"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("marker %s should have been swept: %v", name, err)
		}
	}
	if _, err := os.Stat(young); err != nil {
		t.Fatalf("a marker inside the window stays: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("the young marker and this call's marker should remain, got %d", len(entries))
	}
}

func TestCursorHookStartsTheCaptureDaemon(t *testing.T) {
	tmp := t.TempDir()
	var started []string
	prev := daemonSpawn
	daemonSpawn = func(_ Env, in Input) error {
		started = append(started, in.SessionID)
		return nil
	}
	t.Cleanup(func() { daemonSpawn = prev })

	t.Setenv("STATEFS_AI_STORE", filepath.Join(tmp, "store"))
	env := Env{Self: filepath.Join(tmp, "parley"), DataDir: filepath.Join(tmp, "data"), IdentityPath: filepath.Join(tmp, "no-identity")}
	run(t, env, map[string]any{
		"hook_event_name": "preToolUse",
		"conversation_id": "cursor-1",
		"cwd":             "/repo",
		"tool_name":       "Read",
		"tool_use_id":     "call-1",
	})
	if len(started) != 1 || started[0] != "cursor-1" {
		t.Fatalf("cursor preToolUse started daemons for %q, want [cursor-1]", started)
	}

	started = nil
	run(t, env, map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      "claude-1",
		"cwd":             "/repo",
		"tool_name":       "Read",
	})
	if len(started) != 0 {
		t.Fatalf("claude PreToolUse started daemons for %q", started)
	}
}

// The detached start runs `<self> daemon --session <id> ...`. Only the
// stand-in's write is awaited, with room for a loaded -race run.
func TestSpawnDaemonRunsDaemonForTheSession(t *testing.T) {
	tmp := t.TempDir()
	argv := filepath.Join(tmp, "argv")
	script := filepath.Join(tmp, "parley")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + argv + ".tmp' && mv '" + argv + ".tmp' '" + argv + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	env := Env{Self: script, DataDir: filepath.Join(tmp, "data")}
	if err := spawnDaemon(env, Input{SessionID: "cursor-1", CWD: "/repo"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	var got []byte
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(argv); err == nil {
			got = b
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if want := "daemon\n--session\ncursor-1\n"; !strings.HasPrefix(string(got), want) {
		t.Fatalf("argv:\n%s\nwant prefix:\n%s", got, want)
	}
}

func TestDroppedDuplicateHookDoesNotStartADaemon(t *testing.T) {
	tmp := t.TempDir()
	argv := filepath.Join(tmp, "argv")
	script := filepath.Join(tmp, "parley")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> '"+argv+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STATEFS_AI_STORE", filepath.Join(tmp, "store"))
	env := Env{Self: script, DataDir: filepath.Join(tmp, "data"), IdentityPath: filepath.Join(tmp, "no-identity")}
	payload := map[string]any{
		"hook_event_name": "preToolUse",
		"conversation_id": "cursor-1",
		"cwd":             "/repo",
		"tool_name":       "Read",
		"tool_use_id":     "call-1",
	}
	run(t, env, payload)
	deadline := time.Now().Add(30 * time.Second) // as TestSpawnDaemonRunsDaemonForTheSession
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(argv); err == nil && len(b) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := os.Remove(argv); err != nil {
		t.Fatal(err)
	}
	run(t, env, payload)
	time.Sleep(200 * time.Millisecond)
	if b, err := os.ReadFile(argv); err == nil && len(bytes.TrimSpace(b)) > 0 {
		t.Fatalf("the duplicate hook started a daemon:\n%s", b)
	}
}

func TestRunningDaemonIsNotSpawnedAgain(t *testing.T) {
	tmp := t.TempDir()
	argv := filepath.Join(tmp, "argv")
	script := filepath.Join(tmp, "parley")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> '"+argv+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STATEFS_AI_STORE", filepath.Join(tmp, "store"))
	env := Env{Self: script, DataDir: filepath.Join(tmp, "data"), IdentityPath: filepath.Join(tmp, "no-identity")}
	lock, err := lockDaemon(env, "cursor-1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	run(t, env, map[string]any{
		"hook_event_name": "preToolUse",
		"conversation_id": "cursor-1",
		"cwd":             "/repo",
		"tool_name":       "Read",
		"tool_use_id":     "call-9",
	})
	time.Sleep(200 * time.Millisecond)
	if b, err := os.ReadFile(argv); err == nil && len(bytes.TrimSpace(b)) > 0 {
		t.Fatalf("a live daemon was spawned again:\n%s", b)
	}
}

func spoolLines(t *testing.T, dataDir, session string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dataDir, "spool", session+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if line != "" {
			n++
		}
	}
	return n
}

// The start of a session enrolls only a new machine. A machine with a profile,
// a choice of one, or a key is the person's to set up.
func TestSessionStartEnrollsOnlyANewMachine(t *testing.T) {
	dir := enroll.NewFakeDirectory()
	defer dir.Close()
	for name, setup := range map[string]func(t *testing.T, key string){
		"a profile": func(t *testing.T, _ string) {
			if err := profile.Create(profile.File{Version: profile.Version, Name: "p", Directory: dir.URL(), Auth: profile.Auth{Kind: profile.AuthKeypair}}); err != nil {
				t.Fatal(err)
			}
		},
		"a choice of profile": func(t *testing.T, _ string) {
			if err := errors.Join(os.MkdirAll(profile.Home(), 0o700), os.WriteFile(profile.DefaultPinPath(), []byte("p\n"), 0o600)); err != nil {
				t.Fatal(err)
			}
		},
		"a key of the old layout": func(t *testing.T, _ string) {
			if err := errors.Join(os.MkdirAll(filepath.Dir(identityfile.DefaultPath()), 0o700), os.WriteFile(identityfile.DefaultPath(), []byte("{}"), 0o600)); err != nil {
				t.Fatal(err)
			}
		},
		"nothing": func(*testing.T, string) {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("PARLEY_HOME", filepath.Join(t.TempDir(), "parley"))
			tmp := t.TempDir()
			env := Env{EnrollURL: dir.EnrollURL("laptop-" + strings.ReplaceAll(name, " ", "-")), IdentityPath: filepath.Join(tmp, "identity"), DataDir: tmp}
			setup(t, env.IdentityPath)
			o := run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s1", "cwd": "/repo"})
			_, err := os.Stat(env.IdentityPath)
			if enrolled := err == nil; enrolled != (name == "nothing") {
				t.Errorf("enrolled %v: %s", enrolled, o.AdditionalContext)
			}

			// A choice of a profile that is not there is refused before this rule.
			if name != "nothing" && name != "a choice of profile" && !strings.Contains(o.AdditionalContext, "enrolls only a new machine") {
				t.Errorf("%s", o.AdditionalContext)
			}
		})
	}
}

// The layout from before profiles counts too: more keys, or a directory.
func TestANewMachineHasNothingOfTheOldLayout(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PARLEY_HOME", filepath.Join(t.TempDir(), "parley"))
	conf := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("STATEFS_AI_CONFIG", conf)
	t.Setenv("STATEFS_DIRECTORY", "https://container.example.com")
	env := Env{IdentityPath: filepath.Join(t.TempDir(), "identity")}
	if !newMachine(env) {
		t.Fatal("an empty machine, with STATEFS_DIRECTORY of a container")
	}

	if err := os.WriteFile(conf, []byte(`{"directory":"https://d.example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if newMachine(env) {
		t.Error("a directory of the old layout")
	}

	if err := os.Remove(conf); err != nil {
		t.Fatal(err)
	}

	key := filepath.Join(legacyIdentitiesRoot(), "bot", "identity")
	if err := errors.Join(os.MkdirAll(filepath.Dir(key), 0o700), os.WriteFile(key, []byte("{}"), 0o600)); err != nil {
		t.Fatal(err)
	}

	if newMachine(env) {
		t.Error("a key of the old layout")
	}
}
