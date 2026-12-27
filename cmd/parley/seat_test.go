package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/gatecli"
)

// In a session with a person the gate asks that person, and ends with 0. An
// agent that has nobody there gets a no.
func TestTheGateOfABackgroundAgentAsksNobody(t *testing.T) {
	const head = "154bec2a9f0e1d2c3b4a5968778695a4b3c2d1e0"
	for command, want := range map[string]int{
		"gh pr merge 31 -R acme/app --merge --match-head-commit " + head: 2,
		"kubectl get pods": 2,
		"make test":        0,
	} {
		in, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "session_id": "s", "prompt_id": "p",
			"permission_mode": "acceptEdits", "tool_input": map[string]string{"command": command}})
		var out, errs bytes.Buffer
		io := gatecli.IO{Stdout: &out, Stderr: &errs, Now: time.Now, Getwd: func() (string, error) { return "/work", nil },
			Session: func() string { return "s" }, Derived: func() string { return "" },
			Deps: func(string) gate.Deps {
				return gate.Deps{Approvals: &gate.FakeApprovals{}, Marker: &gate.FakeMarker{}, Recorder: &gate.FakeRecorder{}, Repos: gate.FakeRepos{},
					GitHub: gate.FakeGitHub{Pulls: map[string]gate.Pull{"acme/app#31": {State: "open", Head: head, Base: "main"}}}}
			}}
		if strings.HasPrefix(command, "gh") {
			// The same input with a person there: the gate asks.
			withPerson := io
			withPerson.Stdin = bytes.NewReader(in)
			if code := gatecli.Main([]string{"check", "--hook", "claude"}, withPerson); code != 0 || !strings.Contains(out.String(), `"ask"`) {
				t.Fatalf("the gate does not ask: %d %s", code, out.String())
			}

			out.Reset()
		}

		if code := seatGate(in, io); code != want || out.Len() != 0 {
			t.Errorf("%s: %d, want %d; it says %q", command, code, want, out.String())
		}
	}

	// The switches of a person do not open the gate of an agent with nobody there.
	for _, command := range []string{"kubectl get pods", "git push origin main"} {
		var out, errs bytes.Buffer
		io := gatecli.IO{Stdout: &out, Stderr: &errs, Now: time.Now, Getwd: func() (string, error) { return "/work", nil },
			Session: func() string { return "s" }, Derived: func() string { return "" },
			Deps:  func(string) gate.Deps { return gate.Deps{Repos: gate.FakeRepos{}} },
			Gates: func() gate.Gates { return gate.Gates{GitHubOff: true, KubernetesOff: true} }}
		in := []byte(`{"tool_name":"Bash","tool_input":{"command":"` + command + `"}}`)
		if code := seatGate(in, io); code != 2 {
			t.Errorf("each gate off: %s: %d", command, code)
		}
	}

	if seatGate([]byte("no"), gatecli.IO{}) != 2 {
		t.Error("an input that is not JSON")
	}
}
