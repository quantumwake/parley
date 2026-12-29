package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/bg"
	"github.com/quantumwake/parley/pkg/event"
	bgseat "github.com/quantumwake/parley/pkg/seat"
	"github.com/quantumwake/parley/pkg/store"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// stubClaudeWord makes this test binary speak as `claude` does.
const stubClaudeWord = "stub-claude"

// stubClaude runs the hooks of its settings at the start, and answers each
// prompt with how many it had before, in all its runs.
func stubClaude(args []string) {
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct{ Command string }
		}
	}
	for i, a := range args {
		if a == "--settings" {
			b, _ := os.ReadFile(args[i+1])
			_ = json.Unmarshal(b, &settings)
		}
	}

	for _, group := range settings.Hooks["SessionStart"] {
		cmd := exec.Command("/bin/sh", "-c", group.Hooks[0].Command)
		cmd.Stdin = strings.NewReader(`{"hook_event_name":"SessionStart"}`)
		if cmd.Run() != nil {
			os.Exit(1)
		}
	}

	const file = "prompts"
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		if !strings.Contains(in.Text(), `"type":"user"`) {
			continue
		}

		before, _ := os.ReadFile(file)
		_ = os.WriteFile(file, append(before, '\n'), 0o600)
		_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"type": "result", "subtype": "success",
			"result": fmt.Sprintf("before: %d, session: %q%q", len(before), os.Getenv("CLAUDE_CODE_SESSION_ID"), os.Getenv("PARLEY_IDENTITY"))})
	}
}

// From the command to the answer, with the built parley and a stub of claude.
func TestABackgroundAgentFromStartToResume(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("background agents do not run there")
	}

	dir := t.TempDir()
	bin, repo, home := filepath.Join(dir, "parley"), filepath.Join(dir, "repo"), filepath.Join(dir, "home")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	for _, d := range []string{repo, filepath.Join(home, ".claude", "projects")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\nexec '"+os.Args[0]+"' "+stubClaudeWord+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	key, err := identityfile.Generate("acct-me")
	if err != nil {
		t.Fatal(err)
	}

	if err := identityfile.Write(filepath.Join(home, "key"), key); err != nil {
		t.Fatal(err)
	}

	env := []string{"HOME=" + home, "PARLEY_HOME=" + filepath.Join(home, ".parley"), "PATH=" + dir + ":" + os.Getenv("PATH"),
		"STATEFS_AI_DATA=" + filepath.Join(home, "data"), "STATEFS_AI_CONFIG=" + filepath.Join(home, "config.json"),
		"STATEFS_AI_STORE=file:" + filepath.Join(dir, "store"), "STATEFS_KEY_FILE=" + filepath.Join(home, "key"),
		"PARLEY_FEATURES=bg-agents", "PARLEY_IDENTITY=", "PARLEY_SESSION=a-terminal", "GORACE=atexit_sleep_ms=0"}
	try := func(args ...string) (string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Dir, cmd.Env = repo, env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := try(args...)
		if err != nil {
			t.Fatalf("parley %v: %v\n%s", args, err, out)
		}

		return out
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	if out, err := exec.Command("git", "-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "one", "--allow-empty").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	run("create", "lab")
	t.Cleanup(func() { _, _ = try("bg", "stop", "scout") })
	if out := run("bg", "start", "--name", "scout", "--channel", "lab", "--from", "acct-bo"); !strings.Contains(out, "Who can give it work: acct-me, acct-bo.") {
		t.Fatalf("start: %s", out)
	}

	st, err := store.NewFile(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}

	agent := bg.Agent{Name: "scout", Dir: filepath.Join(home, ".parley", "bg", "agents", "scout")}
	var plan bgPlan
	if err := agent.Plan().Read(&plan); err != nil {
		t.Fatal(err)
	}

	say := func(by string) string {
		e := event.Event{ID: event.NewID(), TSMs: time.Now().UnixMilli(), Source: event.SourceClaudeCode, Kind: event.KindPostComment,
			By: by, Identity: by, Participant: "someone", SessionID: "s", To: "scout", Content: json.RawMessage(`{"text":"hello"}`)}
		if _, err := st.Append(t.Context(), plan.Channels[0].ID, []event.Event{e}, false); err != nil {
			t.Fatal(err)
		}

		return e.ID
	}
	// answers waits for the answer to a post, and gives all answers.
	answers := func(to string) map[string]string {
		t.Helper()
		for range 200 {
			all := map[string]string{}
			for e, err := range st.Scan(t.Context(), plan.Channels[0].ID, 0, 0) {
				if err == nil && e.Kind == event.KindPostAnswer {
					all[e.ReplyTo] += string(e.Content)
				}
			}

			if all[to] != "" {
				return all
			}

			time.Sleep(50 * time.Millisecond)
		}

		t.Fatalf("no answer:\n%s", run("bg", "logs", "scout"))
		return nil
	}

	stranger, mine := say("acct-eve"), say("acct-me")
	all := answers(mine)
	if want := `{"text":"before: 0, session: \"\"\"\""}`; all[mine] != want || all[stranger] != "" {
		t.Fatalf("got %v", all)
	}

	if out, err := try("bg", "resume", "scout"); err == nil {
		t.Fatalf("it runs, and is resumed: %s", out)
	}

	run("bg", "stop", "scout")
	if out := run("bg", "list"); !strings.Contains(out, "stopped") {
		t.Fatalf("list: %s", out)
	}

	// Held, as after too many posts: a person resumes it.
	var rec bgseat.Record
	if err := agent.Record().Read(&rec); err != nil {
		t.Fatal(err)
	}

	rec.State, rec.Reason = bgseat.Held, "woken too often"
	if err := agent.Record().Write(rec); err != nil {
		t.Fatal(err)
	}

	later := say("acct-bo")
	if out := run("bg", "resume", "scout"); !strings.Contains(out, "it was held: woken too often") {
		t.Fatalf("resume: %s", out)
	}

	if all := answers(later); len(all) != 2 || !strings.Contains(all[later], "before: 1,") {
		t.Fatalf("got %v", all)
	}

	run("bg", "stop", "scout")
	if agent.Runs() {
		t.Fatal("it runs after the stop")
	}
}
