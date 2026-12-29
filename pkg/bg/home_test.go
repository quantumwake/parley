package bg

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func agent(t *testing.T, h Home, name string) Agent {
	t.Helper()
	a, err := h.Agent(name)
	if err != nil {
		t.Fatal(err)
	}

	return a
}

func TestThreeAgentsAndEachOnce(t *testing.T) {
	h := Home(t.TempDir())
	var release []func()
	for _, name := range []string{"a", "b", "c"} {
		free, err := h.Claim(agent(t, h, name))
		if err != nil {
			t.Fatal(err)
		}

		release = append(release, free)
	}

	if _, err := h.Claim(agent(t, h, "a")); !errors.Is(err, ErrRuns) {
		t.Fatalf("one agent, two runners: %v", err)
	}

	d := agent(t, h, "d")
	if _, err := h.Claim(d); !errors.Is(err, ErrFull) || d.Runs() {
		t.Fatalf("a fourth agent: %v, runs %v", err, d.Runs())
	}

	if a := agent(t, h, "a"); !a.Runs() {
		t.Fatal("a runs, and is said not to")
	}

	release[0]()
	if a := agent(t, h, "a"); a.Runs() {
		t.Fatal("a was released, and is said to run")
	}

	free, err := h.Claim(d)
	if err != nil {
		t.Fatalf("a place is free: %v", err)
	}

	free()
	release[1]()
	release[2]()
	if all, err := h.Agents(); err != nil || len(all) != 4 {
		t.Fatalf("%v, %v", all, err)
	}
}

func TestAgentNames(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../x", "a/b", "A", "-x", "a b", "a\n", strings.Repeat("a", 33)} {
		if _, err := Home(t.TempDir()).Agent(name); err == nil {
			t.Errorf("%q is a name", name)
		}
	}
}

func TestEnviron(t *testing.T) {
	got := Environ([]string{"HOME=/h", "PATH=/b", "PARLEY_SESSION=s", "PARLEY_IDENTITY=i", "PARLEY_HOME=/p", "PARLEY_PROFILE=q",
		"CLAUDE_CODE_SESSION_ID=s", "CLAUDECODE=1", "CLAUDE_CONFIG_DIR=/c", "CLAUDE_CODE_OAUTH_TOKEN=t", "CODEX_THREAD_ID=x"})
	if want := []string{"HOME=/h", "PATH=/b", "PARLEY_HOME=/p", "PARLEY_PROFILE=q", "CLAUDE_CONFIG_DIR=/c", "CLAUDE_CODE_OAUTH_TOKEN=t"}; !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestWorktree(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}

		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	h := Home(t.TempDir())
	a := agent(t, h, "scout")
	if err := a.AddWorktree(t.Context(), repo); err == nil {
		t.Fatal("a worktree of a repository with no commit")
	}

	for _, f := range []string{"kept", ".env"} {
		if err := os.WriteFile(filepath.Join(repo, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	git("add", "kept")
	git("commit", "-qm", "one")
	for range 2 { // a second start keeps it
		if err := a.AddWorktree(t.Context(), repo); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := os.Stat(filepath.Join(a.Work(), "kept")); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(a.Work(), ".env")); err == nil {
		t.Fatal("the worktree has a file that git does not have")
	}

	if err := agent(t, h, "other").AddWorktree(t.Context(), t.TempDir()); err == nil {
		t.Fatal("a worktree of a folder with no repository")
	}
}

func TestTranscript(t *testing.T) {
	const text = `"post":"01X"`
	row := func(kind string, content any) string {
		b, _ := json.Marshal(map[string]any{"type": kind, "message": map[string]any{"content": content}})
		return string(b) + "\n"
	}
	prompt := "parley: a post\n{" + text + "}"
	for _, c := range []struct {
		name, lines string
		has         bool
	}{
		{"nothing", "", false},
		{"a prompt", row("user", prompt), true},
		{"in parts", row("user", []any{map[string]string{"type": "text", "text": prompt}}), true},
		{"after a long line", row("assistant", strings.Repeat("x", 1<<20)) + row("user", prompt), true},
		{"in a file that it read", row("user", []any{map[string]string{"type": "tool_result", "content": prompt}}), false},
		{"in its own words", row("assistant", prompt), false},
		{"waits in the queue", `{"type":"queue-operation","operation":"enqueue","content":"{\"post\":\"01X\"}"}` + "\n", false},
		{"quoted in another post", row("user", `{"post":"01Y","text":"{\"post\":\"01X\"}"}`), false},
		{"cut in the middle", strings.TrimSuffix(row("user", prompt), "\"}}\n"), true},
	} {
		config := t.TempDir()
		dir := filepath.Join(config, "projects", "-w")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(c.lines), 0o600); err != nil {
			t.Fatal(err)
		}

		has, err := ClaudeTranscript{Config: config, Session: "s1"}.Has(t.Context(), text)
		if err != nil || has != c.has {
			t.Errorf("%s: %v, %v", c.name, has, err)
		}
	}

	if has, err := (ClaudeTranscript{Config: t.TempDir(), Session: "s1"}).Has(t.Context(), text); err == nil {
		t.Errorf("no folder of sessions: %v and no error", has)
	}
}
