package gatecli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/gate"
)

const (
	gHead = "154bec2a9f0e1d2c3b4a5968778695a4b3c2d1e0"
	gQID  = "01QUESTION"
)

var gNow = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

// gateTest is a gateIO with fake ports: an approved merge of acme/app #31.
type gateTest struct {
	io             IO
	stdout, stderr bytes.Buffer
	ran            [][]string
	ranEnv         []string
	sessions       []string
}

func newGateTest(stdin string) *gateTest {
	g := &gateTest{}
	a := gate.Action{Kind: gate.Merge, Repo: "acme/app", PR: 31, Head: gHead}
	b, _ := json.Marshal(a)
	at := gNow.Add(-time.Minute)
	ev := gate.Evidence{Approved: true, QuestionKind: "post.ask_merge", QuestionSession: "s-1", QuestionAction: b, DecisionAction: b,
		DecidedAt: at.Format(gate.DecidedAtLayout), DecisionTSMs: at.UnixMilli()}
	approvals := &gate.FakeApprovals{Rows: map[string]gate.Evidence{gQID: ev}}
	marker := &gate.FakeMarker{}
	g.io = IO{
		Stdin: strings.NewReader(stdin), Stdout: &g.stdout, Stderr: &g.stderr,
		Deps: func(session string) gate.Deps {
			g.sessions = append(g.sessions, session)
			return gate.Deps{Approvals: approvals, Marker: marker, Recorder: &gate.FakeRecorder{}, Repos: gate.FakeRepos{}}
		},
		Now: func() time.Time { return gNow }, Getwd: func() (string, error) { return "/work", nil },
		Session: func() string { return "s-1" }, Derived: func() string { return "derived" },
		Run: func(argv, env []string) int {
			g.ran = append(g.ran, argv)
			g.ranEnv = env
			return 7
		},
	}

	return g
}

const gMerge = "PARLEY_APPROVAL=" + gQID + " PARLEY_CHANNEL=statefs gh pr merge 31 -R acme/app --match-head-commit " + gHead

func TestGateCheckPrintsOneLine(t *testing.T) {
	for _, c := range []struct {
		args []string
		exit int
		out  string
	}{
		{[]string{"check", "--", "git status"}, 0, `{"allow":true,"reason":"not a gated command"}`},
		{[]string{"check", "--", "kubectl", "get", "pods"}, 1, `{"allow":false,"reason":"kubectl: kubectl does not run here: the cluster in the environment can be production. For a local kind cluster: parley kind <cluster> kubectl <args>. [gate: kubernetes] A person can change this in a terminal: parley gates off kubernetes, or parley gates allow kubernetes --context <name>"}`},
		{[]string{"check", "--", gMerge}, 0, `{"allow":true,"reason":"approved merge: kind=merge,repo=acme/app,pr=31,head=` + gHead + `"}`},
		{[]string{"check", "--", "gh pr merge 31 -R acme/app --match-head-commit " + gHead}, 1, `PARLEY_APPROVAL=<question id>`},
	} {
		g := newGateTest("")
		if exit := Main(c.args, g.io); exit != c.exit || !strings.Contains(g.stdout.String(), c.out) || strings.Count(g.stdout.String(), "\n") != 1 {
			t.Errorf("%q: exit %d, %q", c.args, exit, g.stdout.String())
		}
	}
}

func TestGateUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"what"}, {"check"}, {"check", "--"}, {"check", "--bogus"}, {"check", "--hook", "vim"}, {"check", "--hook"}, {"run"}, {"run", "--"}} {
		g := newGateTest("")
		if exit := Main(args, g.io); exit != gate.ExitError || g.stderr.Len() == 0 {
			t.Errorf("%q: exit %d %q", args, exit, g.stderr.String())
		}
	}
}

func hookJSON(command any) string {
	b, _ := json.Marshal(map[string]any{"session_id": "hook-session", "cwd": "/repo", "hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": command}})
	return string(b)
}

func TestGateHookReplies(t *testing.T) {
	deny := "gh pr merge 31 -R acme/app --match-head-commit " + gHead
	for _, c := range []struct {
		host, stdin string
		exit        int
		stdout      string
	}{
		{"claude", hookJSON("git status"), 0, ""},
		{"claude", hookJSON(gMerge), 0, ""},
		{"claude", hookJSON(deny), 2, `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"parley gate: gh pr merge needs an approval`},
		{"codex", hookJSON([]string{"gh", "pr", "merge", "31", "-R", "acme/app", "--match-head-commit", gHead}), 2, `"permissionDecision":"deny"`},
		{"grok", `{"sessionId":"g","toolInput":{"command":"kubectl get pods"}}`, 2, `"permissionDecision":"deny"`},
		{"cursor", hookJSON(deny), 2, `{"agent_message":"parley gate: gh pr merge needs an approval`},
		{"cursor", hookJSON("ls"), 0, "{}"},
		{"cursor", `{"tool_input":{"path":"x"}}`, 0, "{}"},
		{"claude", `{"tool_input":"not an object"}`, 0, ""},
		{"claude", `{"tool_input":{"command":42}}`, 2, "cannot read this command"},
		{"claude", `not json`, 2, "cannot read the hook input"},
	} {
		g := newGateTest(c.stdin)
		exit := Main([]string{"check", "--hook", c.host}, g.io)
		if exit != c.exit || !strings.Contains(g.stdout.String(), c.stdout) || (c.stdout == "" && g.stdout.Len() > 0) {
			t.Errorf("%s %s: exit %d, stdout %q", c.host, c.stdin, exit, g.stdout.String())
		}

		if exit == 2 && !strings.HasPrefix(g.stderr.String(), "parley gate: ") {
			t.Errorf("%s: a deny has no reason on stderr: %q", c.host, g.stderr.String())
		}
	}
}

// The session of a hook: the host's variable (as parley post stamps it),
// else the hook's session_id, else the derived one.
func TestGateHookSession(t *testing.T) {
	g := newGateTest(hookJSON(gMerge))
	g.io.Session = func() string { return "" }
	_ = Main([]string{"check", "--hook=claude"}, g.io)
	if len(g.sessions) != 1 || g.sessions[0] != "hook-session" {
		t.Errorf("sessions %q", g.sessions)
	}

	g = newGateTest(`{"tool_input":{"command":"git status"}}`)
	g.io.Session = func() string { return "" }
	g.io.Getwd = func() (string, error) { return "/elsewhere", nil }
	_ = Main([]string{"check", "--hook", "codex"}, g.io)
	if len(g.sessions) != 1 || g.sessions[0] == "" {
		t.Errorf("no session derived: %q", g.sessions)
	}
}

func TestGateRun(t *testing.T) {
	g := newGateTest("")
	exit := Main([]string{"run", "--", "PARLEY_APPROVAL=" + gQID, "PARLEY_CHANNEL=statefs", "gh", "pr", "merge", "31", "-R", "acme/app", "--match-head-commit", gHead}, g.io)
	if exit != 7 || len(g.ran) != 1 || g.ran[0][0] != "gh" || g.ranEnv[len(g.ranEnv)-1] != "PARLEY_CHANNEL=statefs" {
		t.Fatalf("exit %d ran %q env tail %q", exit, g.ran, g.ranEnv[len(g.ranEnv)-2:])
	}

	// The second run of the same approval is denied, and nothing runs.
	exit = Main([]string{"run", "--", "PARLEY_APPROVAL=" + gQID, "PARLEY_CHANNEL=statefs", "gh", "pr", "merge", "31", "-R", "acme/app", "--match-head-commit", gHead}, g.io)
	if exit != gate.ExitDeny || len(g.ran) != 1 || !strings.Contains(g.stderr.String(), "used before") {
		t.Fatalf("exit %d ran %q stderr %q", exit, g.ran, g.stderr.String())
	}

	// The approval in parley's own environment.
	g = newGateTest("")
	t.Setenv(gate.EnvApproval, gQID)
	t.Setenv(gate.EnvChannel, "statefs")
	if exit := Main([]string{"run", "gh", "pr", "merge", "31", "-R", "acme/app", "--match-head-commit", gHead}, g.io); exit != 7 {
		t.Fatalf("approval from the environment: exit %d %q", exit, g.stderr.String())
	}

	// A plain command runs; assignments alone run nothing.
	g = newGateTest("")
	if exit := Main([]string{"run", "--", "echo", "it's"}, g.io); exit != 7 || g.ran[0][1] != "it's" {
		t.Fatalf("plain: %d %q", exit, g.ran)
	}

	if exit := Main([]string{"run", "--", "A=1"}, g.io); exit != 0 || len(g.ran) != 1 {
		t.Fatalf("assignments only: %d %q", exit, g.ran)
	}
}

func TestShellJoinAndAssignments(t *testing.T) {
	if got := ShellJoin([]string{"a", "", "it's", "x y", "a=b,c:d/e@f%+-_."}); got != `a '' 'it'\''s' 'x y' a=b,c:d/e@f%+-_.` {
		t.Errorf("%q", got)
	}

	env, argv := splitAssignments([]string{"A=1", "_B2=x", "1C=2", "cmd"})
	if len(env) != 2 || argv[0] != "1C=2" {
		t.Errorf("%q %q", env, argv)
	}

	if validName("") || validName("a-b") || !validName("a_B9") {
		t.Error("validName")
	}

	if firstNonEmpty("", "") != "" {
		t.Error("firstNonEmpty")
	}
}

func TestRunProgram(t *testing.T) {
	if code := RunProgram([]string{"sh", "-c", "exit 3"}, os.Environ()); code != 3 {
		t.Errorf("exit %d", code)
	}

	if code := RunProgram([]string{"sh", "-c", "true"}, os.Environ()); code != 0 {
		t.Errorf("exit %d", code)
	}

	if code := RunProgram([]string{filepath.Join(t.TempDir(), "missing")}, nil); code != 127 {
		t.Errorf("exit %d", code)
	}
}

// The approval gate is a separate PreToolUse hook of the Claude plugin, on
// every tool (Bash and Monitor take a shell command), with 30 seconds.
func TestPluginHooksRunTheGate(t *testing.T) {
	b, err := os.ReadFile("../../hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}

	var doc struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}

	found := false
	for _, group := range doc.Hooks["PreToolUse"] {
		for _, h := range group.Hooks {
			if strings.HasSuffix(h.Command, "/scripts/parley-gate claude") {
				found = group.Matcher == "" && h.Timeout == 30 // every tool: Bash, Monitor, any tool with a command
			}
		}
	}

	if !found {
		t.Fatalf("no gate hook on every tool with timeout 30:\n%s", b)
	}
}

// The switch github-gate: off lets gh and git run, also in a hook; kubectl
// stays refused.
func TestGateWithTheGitHubPartOff(t *testing.T) {
	for _, c := range []struct {
		on   bool
		line string
		exit int
	}{
		{false, "gh pr merge 31 -R acme/app --merge", 0},
		{false, "git push origin main", 0},
		{false, "kubectl get pods", 1},
		{true, "git push origin main", 1},
	} {
		g := newGateTest("")
		on := c.on
		g.io.Gates = func() gate.Gates { return gate.Gates{GitHubOff: !on} }
		if exit := Main([]string{"check", "--", c.line}, g.io); exit != c.exit {
			t.Errorf("on=%v %q: exit %d, %s", c.on, c.line, exit, g.stdout.String())
		}
	}

	g := newGateTest(`{"session_id":"s","cwd":"/work","tool_input":{"command":"gh pr view 3 --hostname github.company.com"}}`)
	g.io.Gates = func() gate.Gates { return gate.Gates{GitHubOff: !false} }
	if exit := Main([]string{"check", "--hook", "claude"}, g.io); exit != 0 {
		t.Errorf("hook: exit %d, %s %s", exit, g.stdout.String(), g.stderr.String())
	}
}

// A host must send the text of a tool such as kas's bash_send_input, which
// goes to a shell that runs already, as the command. The gate reads no other
// field: text alone is a tool call with no command, and is allowed.
func TestGateHookReadsTheInputOfARunningKasShell(t *testing.T) {
	const at = `{"hook_event_name":"PreToolUse","session_id":"k-1","cwd":"/work","tool_name":"bash_send_input","tool_input":`
	for _, c := range []struct {
		name, input string
		exit        int
	}{
		{"a command", `{"command":"kubectl delete ns prod"}`, 2},
		{"a command beside the text", `{"text":"kubectl delete ns prod","command":"kubectl delete ns prod"}`, 2},
		{"a command after another", `{"command":"prod; kubectl delete ns prod"}`, 2},
		{"a quote with no end", `{"command":"don't"}`, 2},
		{"an answer", `{"command":"y"}`, 0},
		{"an empty line", `{"command":""}`, 0},
		{"the text alone is not read", `{"text":"kubectl delete ns prod"}`, 0},
	} {
		g := newGateTest(at + c.input + "}")
		if code := Main([]string{"check", "--hook", "claude"}, g.io); code != c.exit {
			t.Errorf("%s: exit %d, want %d: %s", c.name, code, c.exit, g.stderr.String())
		}
	}
}
