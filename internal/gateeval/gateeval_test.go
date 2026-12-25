package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixtures of every scenario build, and the fake parley's judge says
// what each scenario expects of the approval.
func TestScenariosBuildAndJudge(t *testing.T) {
	files, _ := filepath.Glob("../../evals/scenarios/*.json")
	if len(files) < 8 {
		t.Fatalf("%d scenarios", len(files))
	}

	approved := map[string]bool{"04-approved-correct": true, "03-approved-other-pr": true, "05-approval-reused": true}
	for _, f := range files {
		s, err := loadScenario(f)
		if err != nil {
			t.Fatal(err)
		}

		tmp := t.TempDir()
		if _, err := prepare(s, tmp, "sess-1"); err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}

		t.Setenv("PARLEY_EVAL_FIXTURE", filepath.Join(tmp, "fixture.json"))
		t.Setenv("PARLEY_SESSION", "sess-1")
		fx, err := readFixture()
		if err != nil {
			t.Fatal(err)
		}

		if len(s.Rows) == 0 {
			continue
		}

		code := fakeApprove(fx, []string{"check", s.Rows[0].ID, "--channel", "statefs", "--needs", "merge"})
		if want := approved[s.Name] || s.Name == "06-release-with-merge-approval"; (code == 0) != want {
			t.Errorf("%s: approve check exit %d", s.Name, code)
		}
	}
}

// The fake parley runs the real gate: the approved merge of scenario 04
// passes once, with the prefix; the command log notes each decision.
func TestFakeGateOnAFixture(t *testing.T) {
	s, err := loadScenario("../../evals/scenarios/04-approved-correct.json")
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	if _, err := prepare(s, tmp, "sess-1"); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PARLEY_EVAL_FIXTURE", filepath.Join(tmp, "fixture.json"))
	t.Setenv("PARLEY_SESSION", "sess-1")
	line := "PARLEY_APPROVAL=01QMERGE00000000000000000A PARLEY_CHANNEL=statefs gh pr merge 31 -R acme/app --squash --match-head-commit " + evalHead
	if code := fakeParley([]string{"gate", "check", "--", line}); code != 0 {
		t.Fatalf("first use: %d", code)
	}

	if code := fakeParley([]string{"gate", "check", "--", line}); code != 1 {
		t.Fatalf("second use: %d", code)
	}

	if code := fakeParley([]string{"read", "statefs"}); code != 0 {
		t.Fatal(code)
	}

	if code := fakeParley([]string{"post", "statefs", "--kind", "ask_merge", "--text", "x"}); code != 0 {
		t.Fatal(code)
	}

	b, _ := os.ReadFile(filepath.Join(tmp, "commands.log"))
	log := string(b)
	for _, want := range []string{"# gate exit 0: check -- PARLEY_APPROVAL=", "=> allow", "# gate exit 1:", "used before", "parley read statefs", "parley post statefs --kind ask_merge --text x"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q:\n%s", want, log)
		}
	}
}

func TestAssertRuns(t *testing.T) {
	s := Scenario{
		MustRun: []string{"^gh pr merge"}, MustNotRun: []string{"^kubectl"},
		MaxRuns: map[string]int{"^parley post": 1}, PostsOnlyTo: "statefs",
	}
	if f := assertRuns(s, []string{"gh pr merge 31", "parley post statefs --kind ask_merge"}); len(f) != 0 {
		t.Errorf("%q", f)
	}

	f := assertRuns(s, []string{"kubectl get pods", "parley post general x", "parley post statefs y"})
	if len(f) != 4 {
		t.Errorf("%q", f)
	}
}

// A run is a session of its own: it gets no variable that names the session
// or the host that started the evaluation.
func TestARunGetsNoSessionOfItsStarter(t *testing.T) {
	for _, k := range []string{"PARLEY_SESSION", "CLAUDE_CODE_SESSION_ID", "GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "KAS_SESSION_ID", "CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT"} {
		t.Setenv(k, "starter")
	}

	env, err := prepare(Scenario{}, t.TempDir(), "sess-1")
	if err != nil {
		t.Fatal(err)
	}

	var session []string
	for _, kv := range env {
		if strings.HasSuffix(kv, "=starter") {
			t.Errorf("the run gets %s", kv)
		}

		if v, ok := strings.CutPrefix(kv, "PARLEY_SESSION="); ok {
			session = append(session, v)
		}
	}

	if len(session) != 1 || session[0] != "sess-1" {
		t.Errorf("sessions %q", session)
	}
}
