package capture

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
)

func TestDecodeHookClaudeUnchanged(t *testing.T) {
	raw := []byte(`{"hook_event_name":"SessionStart","session_id":"s1","cwd":"/repo","source":"startup"}`)
	in, host, err := DecodeHook(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if host != HostClaude || in.HookEventName != "SessionStart" || in.SessionID != "s1" {
		t.Fatalf("host=%s in=%+v", host, in)
	}
}

func TestDecodeHookAntigravityPreToolUse(t *testing.T) {
	raw := []byte(`{
	  "toolCall": {"name": "run_command", "args": {"CommandLine": "npm test", "Cwd": "/workspace/project"}},
	  "stepIdx": 19,
	  "conversationId": "ec33ebf9-0cba-4100-8142-c61503f6c587",
	  "workspacePaths": ["/workspace/project"],
	  "transcriptPath": "/tmp/transcript.jsonl"
	}`)
	in, host, err := DecodeHook(raw, "PreToolUse")
	if err != nil {
		t.Fatal(err)
	}
	if host != HostAntigravity {
		t.Fatalf("host=%s", host)
	}
	if in.SessionID != "ec33ebf9-0cba-4100-8142-c61503f6c587" || in.ToolName != "run_command" || in.CWD != "/workspace/project" {
		t.Fatalf("%+v", in)
	}
	if in.HookEventName != "PreToolUse" {
		t.Fatalf("event=%s", in.HookEventName)
	}
	var args map[string]any
	if err := json.Unmarshal(in.ToolInput, &args); err != nil || args["CommandLine"] != "npm test" {
		t.Fatalf("args=%s", in.ToolInput)
	}
}

func TestDecodeHookAntigravityFirstInvocationIsSessionStart(t *testing.T) {
	raw := []byte(`{"invocationNum": 0, "conversationId": "c1", "workspacePaths": ["/w"], "transcriptPath": "/t"}`)
	in, host, err := DecodeHook(raw, "PreInvocation")
	if err != nil {
		t.Fatal(err)
	}
	if host != HostAntigravity || in.HookEventName != "SessionStart" || in.Source != "startup" {
		t.Fatalf("%s %+v", host, in)
	}
}

func TestDecodeHookCodexSessionStartByTranscriptPath(t *testing.T) {
	raw := []byte(`{"hook_event_name":"SessionStart","session_id":"thr_1","cwd":"/w","transcript_path":"/Users/a/.codex/sessions/2026/09/25/rollout-2026.jsonl","source":"startup"}`)
	in, host, err := DecodeHook(raw, "SessionStart")
	if err != nil {
		t.Fatal(err)
	}
	if host != HostCodex || in.HookEventName != "SessionStart" || in.SessionID != "thr_1" {
		t.Fatalf("%s %+v", host, in)
	}
}

func TestDecodeHookClaudeProjectNamedRolloutStaysClaude(t *testing.T) {
	raw := []byte(`{"hook_event_name":"SessionStart","session_id":"s1","cwd":"/Users/a/rollout-tracker","transcript_path":"/Users/a/.claude/projects/-Users-a-rollout-tracker/0f3c.jsonl","source":"startup"}`)
	in, host, err := DecodeHook(raw, "SessionStart")
	if err != nil {
		t.Fatal(err)
	}
	if host != HostClaude || in.SessionID != "s1" {
		t.Fatalf("%s %+v", host, in)
	}
	// A rollout basename that happens to sit under .claude is still Claude.
	raw = []byte(`{"hook_event_name":"SessionStart","session_id":"s2","transcript_path":"/Users/a/.claude/projects/x/rollout-2026.jsonl"}`)
	_, host, err = DecodeHook(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if host != HostClaude {
		t.Fatalf("basename under .claude: %s", host)
	}
}

func TestDecodeHookGrokPreToolUse(t *testing.T) {
	raw := []byte(`{
	  "hookEventName": "pre_tool_use",
	  "hook_event_name": "PreToolUse",
	  "sessionId": "grok-1",
	  "cwd": "/repo",
	  "toolName": "run_terminal_command",
	  "toolUseId": "call-1",
	  "toolInput": {"command": "go test"}
	}`)
	in, host, err := DecodeHook(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if host != HostGrok || in.HookEventName != "PreToolUse" || in.SessionID != "grok-1" || in.ToolName != "run_terminal_command" || in.ToolUseID != "call-1" {
		t.Fatalf("%s %+v", host, in)
	}
	ev, ok := FromHook(in, "ren", time.UnixMilli(1_700_000_000_000))
	if !ok || ev.Kind != event.KindToolUse || ev.Source != event.SourceGrok || ev.SessionID != "grok-1" {
		t.Fatalf("ok=%v %+v", ok, ev)
	}
}

// Shapes taken from Cursor's hook docs and from hooks.log for one Cursor
// session: event preToolUse, tool Read, no command text, no email, cwd
// replaced. Cursor sends conversation_id; session_id is absent on preToolUse.
func TestDecodeHookCursorPreToolUse(t *testing.T) {
	raw := []byte(`{
	  "conversation_id": "cursor-1",
	  "generation_id": "gen-1",
	  "model": "composer",
	  "hook_event_name": "preToolUse",
	  "cursor_version": "1.7.2",
	  "workspace_roots": ["/repo"],
	  "tool_name": "Read",
	  "tool_input": {},
	  "tool_use_id": "call-1",
	  "cwd": "/repo"
	}`)
	in, host, err := DecodeHook(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if host != HostCursor || in.HookEventName != "PreToolUse" || in.SessionID != "cursor-1" {
		t.Fatalf("%s %+v", host, in)
	}
	ev, ok := FromHook(in, "ren", time.UnixMilli(1_700_000_000_000))
	if !ok || ev.Kind != event.KindToolUse || ev.SessionID != "cursor-1" || ev.Source != event.SourceCursor {
		t.Fatalf("ok=%v %+v", ok, ev)
	}
}

func TestDecodeHookCursorStopAndSessionEnd(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"sessionStart", "SessionStart"},
		{"postToolUse", "PostToolUse"},
		{"stop", "Stop"},
		{"sessionEnd", "SessionEnd"},
		{"beforeSubmitPrompt", "UserPromptSubmit"},
	} {
		raw := []byte(`{"hook_event_name":"` + c.name + `","conversation_id":"cursor-1","cwd":"/repo"}`)
		in, host, err := DecodeHook(raw, "")
		if err != nil {
			t.Fatal(err)
		}
		if host != HostCursor || in.HookEventName != c.want || in.SessionID != "cursor-1" {
			t.Fatalf("%s: %s %+v", c.name, host, in)
		}
	}
}

// A Claude name is not rewritten, and a model field still marks Codex.
func TestDecodeHookCursorNamesDoNotFoldClaude(t *testing.T) {
	raw := []byte(`{"hook_event_name":"PreToolUse","session_id":"s1","model":"gpt-5","tool_name":"Bash"}`)
	in, host, err := DecodeHook(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if host != HostCodex || in.HookEventName != "PreToolUse" || in.SessionID != "s1" {
		t.Fatalf("%s %+v", host, in)
	}
}

func TestDecodeHookCodexByTurnID(t *testing.T) {
	raw := []byte(`{"hook_event_name":"UserPromptSubmit","session_id":"thr_1","cwd":"/w","turn_id":"t1","prompt":"hi","model":"gpt-5"}`)
	in, host, err := DecodeHook(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if host != HostCodex || in.HookEventName != "UserPromptSubmit" || in.Prompt != "hi" {
		t.Fatalf("%s %+v", host, in)
	}
}

// Claude Code's SessionStart at startup names the model (seen on 2.1.332).
// It is still Claude: its transcript is under ~/.claude/projects.
func TestClaudeSessionStartWithAModelIsClaude(t *testing.T) {
	raw := []byte(`{"session_id":"s1","transcript_path":"/Users/me/.claude/projects/-w/s1.jsonl","cwd":"/w","hook_event_name":"SessionStart","source":"startup","model":"claude-haiku-5-5"}`)
	_, host, err := DecodeHook(raw, "")
	if err != nil {
		t.Fatal(err)
	}

	if host != HostClaude {
		t.Fatalf("host %q, want claude", host)
	}
}

// Cursor's prompt event has no cwd: the first open folder is where it runs.
func TestDecodeHookCursorWorkspace(t *testing.T) {
	for raw, want := range map[string]string{
		`{"hook_event_name":"beforeSubmitPrompt","conversation_id":"c","workspace_roots":["/a","/b"]}`:        "/a",
		`{"hook_event_name":"preToolUse","conversation_id":"c","workspace_roots":["/a","/b"],"cwd":"/b/sub"}`: "/b/sub",
	} {
		in, _, err := DecodeHook([]byte(raw), "")
		if err != nil || in.CWD != want || len(in.WorkspaceRoots) != 2 {
			t.Errorf("%s: %q %v %v", raw, in.CWD, in.WorkspaceRoots, err)
		}
	}
}
