package plugin

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/agentaccess"
	"github.com/quantumwake/parley/pkg/capture"
	"github.com/quantumwake/parley/pkg/event"
)

// hostEnv sets the variables that name an agent host, and clears the rest.
func hostEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for _, k := range []string{"PARLEY_SESSION", "CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_ENTRYPOINT", "GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "KAS_SESSION_ID", "ANTIGRAVITY_SOURCE_METADATA"} {
		t.Setenv(k, env[k])
	}
}

// kas sets CLAUDE_CODE_SESSION_ID to its own id for a parley that does not
// know it. Whatever is set, an agent session is never taken for a person.
func TestWhichHostItIs(t *testing.T) {
	for _, c := range []struct {
		name          string
		env           map[string]string
		host, session string
		claude        bool
	}{
		{"kas only", map[string]string{"KAS_SESSION_ID": "k1"}, "kas", "k1", false},
		{"kas as it is today", map[string]string{"KAS_SESSION_ID": "k1", "CLAUDE_CODE_SESSION_ID": "k1", "PARLEY_SESSION": "k1", "CLAUDE_CODE_ENTRYPOINT": "kas"}, "kas", "k1", false},
		{"kas started in Claude Code", map[string]string{"KAS_SESSION_ID": "k1", "CLAUDE_CODE_SESSION_ID": "k1", "CLAUDECODE": "1"}, "kas", "k1", false},
		{"Claude Code started in kas", map[string]string{"KAS_SESSION_ID": "k1", "CLAUDE_CODE_SESSION_ID": "c1", "CLAUDECODE": "1"}, "claude-code", "c1", true},
		{"Codex started in kas", map[string]string{"KAS_SESSION_ID": "k1", "CODEX_THREAD_ID": "x1"}, "codex", "x1", false},
		{"Claude Code", map[string]string{"CLAUDE_CODE_SESSION_ID": "c1", "CLAUDECODE": "1"}, "claude-code", "c1", true},
		{"a blank id", map[string]string{"KAS_SESSION_ID": " "}, "", "", false},
		{"a person", nil, "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			hostEnv(t, c.env)
			if got := hostFromEnv(); got != c.host {
				t.Errorf("host %q, want %q", got, c.host)
			}

			if got := HostSessionFromEnv(); got != c.session {
				t.Errorf("session %q, want %q", got, c.session)
			}

			if got := AgentSessionFromEnv(); got != c.session {
				t.Errorf("agent session %q, want %q", got, c.session)
			}

			if got := OnClaude(); got != c.claude {
				t.Errorf("OnClaude %v", got)
			}
		})
	}
}

// The guards of this package ask agentHost: with only the kas variable set,
// each one refuses, and names kas.
func TestTheGuardsHoldInAKasSession(t *testing.T) {
	fixedClock(t)
	env := pinEnv(t)
	hostEnv(t, map[string]string{"KAS_SESSION_ID": "k1"})
	prev := agentHost
	agentHost = hostFromEnv
	t.Cleanup(func() { agentHost = prev })

	if _, err := AllowDelegation(DelegationRequest{Session: "k1", Profile: "p"}); !errors.Is(err, ErrActAsRefused) || !strings.Contains(err.Error(), "(kas)") {
		t.Errorf("a delegation: %v", err)
	}

	_, _, _ = PinGateway(context.Background(), env, dirOf(svc(testGW)))
	_, _, _ = PinGateway(context.Background(), env, dirOf(svc(testGW2)))
	if _, err := ConfirmGateway(env); !errors.Is(err, ErrNotInTerminal) {
		t.Errorf("a gateway: %v", err)
	}
}

// kas sends the payload of Claude Code. The row says kas when the payload is
// of the session that the environment names.
func TestAKasHookIsRecordedAsKas(t *testing.T) {
	kas := map[string]string{"KAS_SESSION_ID": "k1", "CLAUDE_CODE_SESSION_ID": "k1"}
	for _, c := range []struct {
		name, payload string
		env           map[string]string
		want          event.Source
		session       string
	}{
		{"kas", "k1", kas, event.SourceKas, "k1"},
		{"kas, no id in the payload", "", kas, event.SourceKas, "k1"},
		{"another session", "c1", kas, event.SourceClaudeCode, "c1"},
		{"Claude Code", "c1", map[string]string{"CLAUDE_CODE_SESSION_ID": "c1"}, event.SourceClaudeCode, "c1"},
	} {
		hostEnv(t, c.env)
		in, _, err := capture.DecodeHook([]byte(`{"hook_event_name":"UserPromptSubmit","session_id":"`+c.payload+`","prompt":"hi"}`), "")
		if err != nil {
			t.Fatal(err)
		}

		kasOrClaude(&in)
		if e, ok := capture.FromHook(in, "alice", time.Now()); !ok || e.Source != c.want || e.SessionID != c.session {
			t.Errorf("%s: %q in session %q", c.name, e.Source, e.SessionID)
		}
	}
}

// Nothing can wake kas, so no hook tells its agent to start a wait.
func TestAKasSessionIsNotToldToStartAWait(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111")
	a := s["aaaaaaaa-1111"]
	follow(t, a, "issues")
	hostEnv(t, map[string]string{"KAS_SESSION_ID": a.Session, "CLAUDE_CODE_SESSION_ID": a.Session, "CLAUDECODE": "1"})
	if err := Arm(a); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"SessionStart", "UserPromptSubmit"} {
		var out bytes.Buffer
		if err := Handle(context.Background(), a, strings.NewReader(`{"hook_event_name":"`+name+`","session_id":"`+a.Session+`"}`), &out); err != nil {
			t.Fatal(err)
		}

		said := out.String()
		if !strings.Contains(said, "kas cannot be woken by a post yet") || strings.Contains(said, "wait -timeout") || strings.Contains(said, "background") {
			t.Errorf("%s says %s", name, said)
		}
	}
}

// The listener serves every session on the machine and is none itself: it
// starts with no session's id, of any host.
func TestTheListenerStartsWithNoSessionsID(t *testing.T) {
	environ := []string{"PATH=/bin", "STATEFS_KEY_FILE=/k", "PARLEY_IDENTITY=me", "PARLEY_SESSIONS=other"}
	for _, k := range sessionVars {
		environ = append(environ, k+"=s1")
	}

	if got, want := listenerEnviron(environ), []string{"PATH=/bin", "STATEFS_KEY_FILE=/k", "PARLEY_SESSIONS=other"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// A kas seat joins the channels it is granted, and is not told to listen.
func TestAKasSeatJoinsItsChannelsWithNoWait(t *testing.T) {
	seat, main, _ := projectSeat(t)
	stubGranted(t, []agentaccess.AgentChannel{{Namespace: main, Name: "studio"}}, nil)
	hostEnv(t, map[string]string{"KAS_SESSION_ID": seat.Session})
	if got := workflowContext(context.Background(), seat); !strings.Contains(got, "it was granted: studio") || strings.Contains(got, "wait") {
		t.Errorf("it says %s", got)
	}
}
