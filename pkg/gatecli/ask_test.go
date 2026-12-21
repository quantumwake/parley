package gatecli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/gate"
)

const askLine = "gh pr merge 31 -R acme/app --merge --match-head-commit " + gHead

// hookOf is the input of a hook with the given fields.
func hookOf(command string, camel bool, more map[string]any) string {
	in := map[string]any{"cwd": "/work", "hook_event_name": "PreToolUse", "session_id": "s", "tool_input": map[string]any{"command": command}}
	if camel {
		in["hookEventName"], in["sessionId"], in["toolInput"] = "pre_tool_use", "s", in["tool_input"]
	}

	for k, v := range more {
		in[k] = v
	}

	b, _ := json.Marshal(in)
	return string(b)
}

func askTest(stdin string) *gateTest {
	g := newGateTest(stdin)
	deps := g.io.Deps
	g.io.Deps = func(session string) gate.Deps {
		d := deps(session)
		d.GitHub = gate.FakeGitHub{Pulls: map[string]gate.Pull{"acme/app#31": {State: "open", Head: gHead, Base: "main"}}}
		return d
	}
	return g
}

// The hook asks only in a CLI and a mode that is known to ask a person. Every
// other one gets the refusal: a CLI that does not know "ask" runs the command.
func TestHookAsksOnlyWhereAPersonAnswers(t *testing.T) {
	type m = map[string]any
	for _, c := range []struct {
		name, host string
		in         string
		ask        bool
	}{
		{"Claude Code", "claude", hookOf(askLine, false, m{"prompt_id": "p", "permission_mode": "default"}), true},
		{"Claude Code 2.1.353 sends its model too", "claude", hookOf(askLine, false, m{"prompt_id": "p", "permission_mode": "auto", "model": "m", "effort": m{"level": "high"}, "context_window": m{}, "tool_use_id": "toolu_1"}), true},
		{"Claude Code, auto mode", "claude", hookOf(askLine, false, m{"prompt_id": "p", "permission_mode": "auto"}), true},
		{"Claude Code, plan mode", "claude", hookOf(askLine, false, m{"prompt_id": "p", "permission_mode": "plan"}), true},
		{"Claude Code, a sub-agent", "claude", hookOf(askLine, false, m{"prompt_id": "p", "permission_mode": "acceptEdits", "agent_id": "a"}), true},
		{"Claude Code, no permissions", "claude", hookOf(askLine, false, m{"prompt_id": "p", "permission_mode": "bypassPermissions"}), false},
		{"Claude Code, dontAsk", "claude", hookOf(askLine, false, m{"prompt_id": "p", "permission_mode": "dontAsk"}), false},
		{"Claude Code, a new mode", "claude", hookOf(askLine, false, m{"prompt_id": "p", "permission_mode": "other"}), false},
		{"Claude Code, no mode", "claude", hookOf(askLine, false, m{"prompt_id": "p"}), false},
		{"an old Claude Code", "claude", hookOf(askLine, false, m{"permission_mode": "default"}), false},
		{"another event of Claude Code", "claude", hookOf(askLine, false, m{"prompt_id": "p", "permission_mode": "default", "hook_event_name": "PermissionRequest"}), false},
		{"Grok with no session", "grok", hookOf(askLine, true, m{"permissionMode": "default", "sessionId": ""}), false},
		{"Codex", "codex", hookOf(askLine, false, m{"turn_id": "t", "model": "gpt", "permission_mode": "default"}), false},
		{"Codex with the Claude plugin", "claude", hookOf(askLine, false, m{"turn_id": "t", "model": "gpt", "permission_mode": "default"}), false},
		{"Codex with only its turn", "claude", hookOf(askLine, false, m{"prompt_id": "p", "turn_id": "t", "permission_mode": "default"}), false},
		{"Grok's input in the hook of Codex", "codex", hookOf(askLine, true, m{"permissionMode": "default"}), false},
		{"Grok's input in the hook of Cursor", "cursor", hookOf(askLine, true, m{"permissionMode": "default"}), false},
		{"Cursor", "cursor", hookOf(askLine, false, m{"conversation_id": "c", "permission_mode": "default"}), false},
		{"Cursor with the Claude plugin", "claude", hookOf(askLine, false, m{"prompt_id": "p", "conversation_id": "c", "permission_mode": "default"}), false},
		{"Cursor's version", "claude", hookOf(askLine, false, m{"prompt_id": "p", "cursor_version": "2", "permission_mode": "default"}), false},
		{"Grok", "grok", hookOf(askLine, true, m{"permissionMode": "default"}), true},
		{"Grok, always approve", "grok", hookOf(askLine, true, m{"permissionMode": "bypassPermissions"}), true},
		{"Grok with the Claude plugin", "claude", hookOf(askLine, true, m{"permissionMode": "bypassPermissions"}), true},
		{"Grok, dontAsk", "grok", hookOf(askLine, true, m{"permissionMode": "dontAsk"}), false},
		{"an old Grok", "grok", hookOf(askLine, true, nil), false},
		{"Claude's input in the hook of Grok", "grok", hookOf(askLine, false, m{"prompt_id": "p", "permission_mode": "default"}), false},
	} {
		g := askTest(c.in)
		exit := Main([]string{"check", "--hook", c.host}, g.io)
		out := g.stdout.String()
		if c.ask {
			want := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"ask","permissionDecisionReason":"parley gate asks you: Merge PR 31 of acme/app into main, at commit ` + gHead + `?"}}` + "\n"
			if exit != 0 || out != want || g.stderr.Len() > 0 {
				t.Errorf("%s: exit %d %q %q", c.name, exit, out, g.stderr.String())
			}

			continue
		}

		if exit != 2 || strings.Contains(out, `"ask"`) || !strings.Contains(g.stderr.String(), "needs an approval") {
			t.Errorf("%s: exit %d %q %q", c.name, exit, out, g.stderr.String())
		}
	}
}

// Without a hook there is no prompt of a CLI, so nothing asks.
func TestCheckAndRunNeverAsk(t *testing.T) {
	for _, args := range [][]string{{"check", "--", askLine}, append([]string{"run", "--"}, strings.Fields(askLine)...)} {
		g := askTest("")
		if exit := Main(args, g.io); exit != gate.ExitDeny || strings.Contains(g.stdout.String()+g.stderr.String(), `"ask"`) || len(g.ran) > 0 {
			t.Errorf("%q: exit %d %q", args[0], exit, g.stdout.String())
		}
	}
}

// A push of HEAD passes only when the CLI says where its shell is.
func TestPushOfHeadNeedsTheDirectory(t *testing.T) {
	type m = map[string]any
	const line = "git push origin HEAD"
	claude := m{"prompt_id": "p", "permission_mode": "bypassPermissions"}
	for _, c := range []struct {
		name, host, in string
		allow          bool
	}{
		{"Claude Code", "claude", hookOf(line, false, claude), true},
		{"Claude Code with no cwd", "claude", hookOf(line, false, m{"prompt_id": "p", "cwd": ""}), false},
		{"Grok", "grok", hookOf(line, true, m{"permissionMode": "default"}), false},
		{"Grok with the Claude plugin", "claude", hookOf(line, true, m{"permissionMode": "default"}), false},
		{"Codex with the Claude plugin", "claude", hookOf(line, false, m{"turn_id": "t"}), false},
		{"Cursor", "cursor", hookOf(line, false, m{"conversation_id": "c"}), false},
	} {
		g := askTest(c.in)
		deps := g.io.Deps
		g.io.Deps = func(session string) gate.Deps {
			d := deps(session)
			d.Repos = gate.FakeRepos{Remotes: map[string]string{"origin": "acme/app"}, Heads: map[string]string{"/work": "x"}}
			return d
		}
		exit := Main([]string{"check", "--hook", c.host}, g.io)
		if allowed := exit == 0 && !strings.Contains(g.stdout.String(), "deny"); allowed != c.allow {
			t.Errorf("%s: exit %d, %s", c.name, exit, g.stdout.String())
		}
	}
}
