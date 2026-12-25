package plugin

import (
	"testing"

	"github.com/quantumwake/parley/pkg/procsession"
)

func TestSessionFromEnvFirstSetWins(t *testing.T) {
	t.Setenv("PARLEY_SESSION", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("GROK_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CURSOR_CONVERSATION_ID", "")
	t.Setenv("KAS_SESSION_ID", "")
	t.Setenv("ANTIGRAVITY_SOURCE_METADATA", "")
	if HostSessionFromEnv() != "" {
		t.Fatal("none set")
	}

	// With no host's id, every process still has one: derived.
	if !procsession.IsDerived(SessionFromEnv()) {
		t.Fatalf("no host set, and the session %q is not a derived one", SessionFromEnv())
	}

	t.Setenv("GROK_SESSION_ID", "grok-1")
	if SessionFromEnv() != "grok-1" {
		t.Fatalf("Grok alone: %q", SessionFromEnv())
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-1")
	if SessionFromEnv() != "claude-1" {
		t.Fatalf("Claude wins over Grok when both are set: %q", SessionFromEnv())
	}

	t.Setenv("PARLEY_SESSION", "parley-1")
	if SessionFromEnv() != "parley-1" {
		t.Fatalf("PARLEY_SESSION is the product name and wins: %q", SessionFromEnv())
	}
}

func TestSessionFromEnvReadsCodexThread(t *testing.T) {
	t.Setenv("PARLEY_SESSION", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("GROK_SESSION_ID", "")
	t.Setenv("CODEX_SESSION_ID", "other")
	t.Setenv("CODEX_THREAD_ID", "thread-1")
	t.Setenv("CURSOR_CONVERSATION_ID", "cursor-1")
	if SessionFromEnv() != "thread-1" {
		t.Fatalf("CODEX_THREAD_ID is the hook session: %q", SessionFromEnv())
	}
}

func TestSessionFromEnvReadsCursorConversation(t *testing.T) {
	t.Setenv("PARLEY_SESSION", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("GROK_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CURSOR_CONVERSATION_ID", "cursor-1")
	if SessionFromEnv() != "cursor-1" {
		t.Fatalf("CURSOR_CONVERSATION_ID is the session: %q", SessionFromEnv())
	}

	t.Setenv("CODEX_THREAD_ID", "thread-1")
	if SessionFromEnv() != "thread-1" {
		t.Fatalf("a named harness id wins over Cursor: %q", SessionFromEnv())
	}
}

func TestSessionFromEnvReadsAntigravityMetadata(t *testing.T) {
	t.Setenv("PARLEY_SESSION", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("GROK_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CURSOR_CONVERSATION_ID", "")
	t.Setenv("KAS_SESSION_ID", "")
	t.Setenv("ANTIGRAVITY_SOURCE_METADATA", `{"tool":{"conversationId":"agy-1","other":"x"}}`)
	if SessionFromEnv() != "agy-1" {
		t.Fatalf("conversationId: %q", SessionFromEnv())
	}

	t.Setenv("ANTIGRAVITY_SOURCE_METADATA", `{"tool":{}}`)
	if HostSessionFromEnv() != "" {
		t.Fatalf("absent conversationId is no host session: %q", HostSessionFromEnv())
	}

	t.Setenv("ANTIGRAVITY_SOURCE_METADATA", `not json`)
	if HostSessionFromEnv() != "" {
		t.Fatalf("bad JSON is no host session: %q", HostSessionFromEnv())
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-1")
	t.Setenv("ANTIGRAVITY_SOURCE_METADATA", `{"tool":{"conversationId":"agy-1"}}`)
	if SessionFromEnv() != "claude-1" {
		t.Fatalf("a named harness id wins: %q", SessionFromEnv())
	}
}

func TestEnvFromProcessSessionIsGrok(t *testing.T) {
	t.Setenv("PARLEY_SESSION", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("GROK_SESSION_ID", "01a0bf7d-dba2-72a0-ac04-b6ac78805fbb")
	if got := EnvFromProcess().Session; got != "01a0bf7d-dba2-72a0-ac04-b6ac78805fbb" {
		t.Fatalf("EnvFromProcess uses GROK_SESSION_ID: %q", got)
	}
}
