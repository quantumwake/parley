package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/scope"
)

// realScope makes the hooks read pkg/scope under a temp parley home, for
// one test. TestMain otherwise keeps parley on for every test.
func realScope(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PARLEY_HOME", filepath.Join(home, ".parley"))
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(home, "config.json"))
	ScopeAt = scope.For
	t.Cleanup(func() {
		ScopeAt = func(string, string) scope.Answer { return scope.Answer{On: true, Source: scope.SourceBuiltIn} }
	})
}

// countingServer answers 404 to everything and counts what it was asked.
func countingServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.NotFound(w, nil)
	}))
	t.Cleanup(ts.Close)
	return ts, &hits
}

// When parley is off for the directory, every hook answers the empty
// result and does nothing else: nothing in the agent's context, nothing on
// disk, nothing on the network, and no enrollment even with an enrollment
// URL waiting.
func TestHooksDoNothingWhereParleyIsOff(t *testing.T) {
	for name, turnOff := range map[string]func() error{
		"off for the machine": func() error { _, err := scope.SetMachine(false); return err },
		"off for the session": func() error { _, _, err := scope.SetSession("s-off", false); return err },
	} {
		t.Run(name, func(t *testing.T) { hooksDoNothing(t, turnOff) })
	}
}

func hooksDoNothing(t *testing.T, turnOff func() error) {
	realScope(t)
	if err := turnOff(); err != nil {
		t.Fatal(err)
	}

	ts, hits := countingServer(t)
	data := t.TempDir()
	project := t.TempDir()
	env := Env{
		EnrollURL:    ts.URL + "/enroll?token=en_never",
		Directory:    ts.URL,
		StatefsAI:    ts.URL,
		IdentityPath: filepath.Join(data, "identity"),
		DataDir:      data,
	}

	for _, ev := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "SubagentStart", "SubagentStop", "Stop", "SessionEnd"} {
		b, _ := json.Marshal(map[string]any{"hook_event_name": ev, "session_id": "s-off", "cwd": project, "prompt": "secret", "tool_name": "Bash", "tool_use_id": "t1"})
		var out bytes.Buffer
		if err := Handle(context.Background(), env, bytes.NewReader(b), &out); err != nil {
			t.Fatalf("%s: %v", ev, err)
		}

		if got := strings.TrimSpace(out.String()); got != "{}" {
			t.Fatalf("%s: stdout %q, want {}", ev, got)
		}
	}

	if n := hits.Load(); n != 0 {
		t.Fatalf("the hooks made %d network calls where parley is off", n)
	}

	if left := filesUnder(t, data); len(left) > 0 {
		t.Fatalf("the hooks wrote %v where parley is off", left)
	}

	if _, err := os.Stat(env.IdentityPath); !os.IsNotExist(err) {
		t.Fatalf("enrolled where parley is off: %v", err)
	}

	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	for _, k := range []string{"GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "KAS_SESSION_ID"} {
		t.Setenv(k, "")
	}

	b, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": "s-off", "cwd": project})
	if code := RewakeHook(context.Background(), env, bytes.NewReader(b), &bytes.Buffer{}); code != 0 {
		t.Fatalf("rewake hook exit %d where parley is off", code)
	}

	if left := filesUnder(t, data); len(left) > 0 {
		t.Fatalf("the rewake hook wrote %v where parley is off", left)
	}
}

// The same machine, with the project or the session turned on: the start enrolls
// as it always did. This is what proves the test above is not passing
// because the hook was never going to do anything.
func TestHooksRunWhereParleyIsTurnedOn(t *testing.T) {
	for name, turnOn := range map[string]func(project string) error{
		"on for the project": func(p string) error { _, _, err := scope.SetProject(p, true); return err },
		"on for the session": func(string) error { _, _, err := scope.SetSession("s-on", true); return err },
	} {
		t.Run(name, func(t *testing.T) { hooksRun(t, turnOn) })
	}
}

func hooksRun(t *testing.T, turnOn func(project string) error) {
	realScope(t)
	if _, err := scope.SetMachine(false); err != nil {
		t.Fatal(err)
	}

	project := t.TempDir()
	if err := turnOn(project); err != nil {
		t.Fatal(err)
	}

	dir := enroll.NewFakeDirectory()
	defer dir.Close()
	data := t.TempDir()
	env := Env{EnrollURL: dir.EnrollURL("scoped-agent"), IdentityPath: filepath.Join(data, "identity"), DataDir: data}
	b, _ := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "s-on", "cwd": project})
	var out bytes.Buffer
	if err := Handle(context.Background(), env, bytes.NewReader(b), &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), `enrolled this machine as \"scoped-agent\"`) {
		t.Fatalf("session start in a project that turned parley on: %s", out.String())
	}

	if _, err := os.Stat(filepath.Join(data, "hooks.log")); err != nil {
		t.Fatalf("hooks.log: %v", err)
	}
}

// filesUnder lists every file below dir.
func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, path)
		}
		return nil
	})
	return out
}
