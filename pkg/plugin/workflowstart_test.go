package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/quantumwake/parley/pkg/agentaccess"
	"github.com/quantumwake/parley/pkg/enroll"
)

// enrolledSeat is an enrolled machine whose seat is named reviewer, with no
// persona, so a session start reads only the workflow.
func enrolledSeat(t *testing.T) Env {
	t.Helper()
	dir := enroll.NewFakeDirectory()
	t.Cleanup(dir.Close)
	tmp := t.TempDir()
	env := Env{EnrollURL: dir.EnrollURL("laptop-agent"), IdentityPath: filepath.Join(tmp, "identity"), DataDir: tmp, Directory: dir.URL()}
	stubPersona(t, "reviewer", func(context.Context, Env, string) (agentaccess.Persona, error) {
		return agentaccess.Persona{}, agentaccess.ErrNoPersona
	})
	_ = run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s0"})
	env.EnrollURL = ""
	return env
}

var studioWorkflow = agentaccess.Workflow{
	Stages: []agentaccess.WorkflowStage{
		{Key: "build", Milestone: "in_progress", Checks: []string{"tests pass"}},
		{Key: "review", Milestone: "ready", Checks: []string{"passed at the merging commit"}},
		{Key: "deploy", Milestone: "done", Checks: []string{"healthz 200"}},
	},
	Objectives: []agentaccess.WorkflowObjective{{Objective: "01OBJ", Goal: "10 organizations on Cloud", Namespace: "ns1"}},
}

func stubChannels(t *testing.T, ch []workflowChannel) {
	t.Helper()
	prev := followedForWorkflow
	followedForWorkflow = func(Env) []workflowChannel { return ch }
	t.Cleanup(func() { followedForWorkflow = prev })
}

// Session start tells the seat the channels it follows: the stages in
// order, which are its own and their checks, and the objectives to point
// work at. The channel is the board, so the text names no --project. A
// prompt does not read it again.
func TestSessionStartInjectsTheSeatsWorkflow(t *testing.T) {
	env := enrolledSeat(t)
	stubChannels(t, []workflowChannel{{ID: "ns1", Name: "Studio"}})
	wf := studioWorkflow
	wf.Stages = append([]agentaccess.WorkflowStage(nil), studioWorkflow.Stages...)
	wf.Stages[1].Agents = []agentaccess.StageAgent{{Handle: "reviewer"}}
	var channels []string
	stubWorkflow(t, wf, nil)
	prev := fetchWorkflow
	fetchWorkflow = func(ctx context.Context, e Env, id string) (agentaccess.Workflow, error) {
		channels = append(channels, id)
		return prev(ctx, e, id)
	}

	o := run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s1"})
	for _, want := range []string{
		"Workflow:", `Channel "Studio"`, "Namespace ns1", "build (in_progress)", "review (ready, yours) checks: passed at the merging commit",
		"deploy (done)", "10 organizations on Cloud (--objective 01OBJ)", "out of approved, from an approver",
	} {
		if !strings.Contains(o.AdditionalContext, want) {
			t.Fatalf("context lacks %q: %s", want, o.AdditionalContext)
		}
	}
	workflowText := o.AdditionalContext
	if i := strings.Index(workflowText, "\nWorkflow:\n"); i >= 0 {
		workflowText = workflowText[i:]
	}
	// The enrolled-session line still names the optional --project flag.
	// The workflow text must not: the channel is the board, and another
	// stage's checks stay off this seat.
	if strings.Contains(workflowText, "tests pass") || strings.Contains(workflowText, "--project") {
		t.Fatalf("checks stay on the seat's own stage, and the board is the channel: %s", workflowText)
	}
	if len(channels) != 1 || channels[0] != "ns1" {
		t.Fatalf("one read, of the channel: %v", channels)
	}

	o = run(t, env, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "s1", "prompt": "hi"})
	if strings.Contains(o.AdditionalContext, "Workflow:") || len(channels) != 1 {
		t.Fatalf("a prompt does not read the workflow again: %s", o.AdditionalContext)
	}
}

// No followed channel, no workflow, or a down API adds nothing and the
// session still starts; only a real failure is logged.
func TestSessionStartWithNoWorkflowStillStarts(t *testing.T) {
	env := enrolledSeat(t)
	for _, tc := range []struct {
		name     string
		channels []workflowChannel
		workflow error
		logged   bool
	}{
		{"no channels", nil, nil, false},
		{"no workflow", []workflowChannel{{ID: "ns1", Name: "Studio"}}, agentaccess.ErrNoWorkflow, false},
		{"workflow down", []workflowChannel{{ID: "ns1", Name: "Studio"}}, errors.New("statefs.ai is unavailable: workflow"), true},
	} {
		stubChannels(t, tc.channels)
		stubWorkflow(t, studioWorkflow, tc.workflow)
		_ = os.Remove(filepath.Join(env.DataDir, "hooks.log"))
		o := run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s-" + tc.name})
		if strings.Contains(o.AdditionalContext, "Workflow:") || !strings.Contains(o.AdditionalContext, "enrolled") {
			t.Fatalf("%s: %s", tc.name, o.AdditionalContext)
		}
		log, _ := os.ReadFile(filepath.Join(env.DataDir, "hooks.log"))
		if got := strings.Contains(string(log), `"what":"workflow"`); got != tc.logged {
			t.Fatalf("%s: logged %v:\n%s", tc.name, got, log)
		}
	}
}

// A channel with no workflow does not take one of the five slots.
// The first channels here 404; the later ones are the ones described.
func TestSessionStartCountsOnlyChannelsWithAWorkflow(t *testing.T) {
	env := enrolledSeat(t)
	var many []workflowChannel
	for i := 0; i < 10; i++ {
		many = append(many, workflowChannel{ID: fmt.Sprintf("ns%d", i), Name: "P"})
	}
	stubChannels(t, many)
	prev := fetchWorkflow
	fetchWorkflow = func(_ context.Context, _ Env, id string) (agentaccess.Workflow, error) {
		n, _ := strconv.Atoi(strings.TrimPrefix(id, "ns"))
		if n < 4 {
			return agentaccess.Workflow{}, agentaccess.ErrNoWorkflow
		}
		return studioWorkflow, nil
	}
	t.Cleanup(func() { fetchWorkflow = prev })
	o := run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s-cap"})
	if strings.Count(o.AdditionalContext, `Channel "P"`) != maxStartProjects || !strings.Contains(o.AdditionalContext, "(and 1 more channels)") {
		t.Fatalf("context: %s", o.AdditionalContext)
	}
	log, _ := os.ReadFile(filepath.Join(env.DataDir, "hooks.log"))
	if strings.Contains(string(log), `"what":"workflow"`) {
		t.Fatalf("a missing workflow is not a failure:\n%s", log)
	}
}

// A placement with a handle matches that handle only. A placement with no
// handle covers every seat of that identity, and a seat named after the
// identity does not inherit another handle's placement (review).
func TestStageIsMine(t *testing.T) {
	const mac = "agent-a1b2c3d4"
	cases := []struct {
		name           string
		agents         []agentaccess.StageAgent
		seat, identity string
		want           bool
	}{
		{"handle match", []agentaccess.StageAgent{{Handle: "reviewer", Identity: mac}}, "reviewer", mac, true},
		{"identity only covers every seat of it", []agentaccess.StageAgent{{Identity: mac}}, "reviewer", mac, true},
		{"a seat named after the identity is not another handle", []agentaccess.StageAgent{{Identity: mac, Handle: "builder"}}, mac, mac, false},
		{"a different identity", []agentaccess.StageAgent{{Identity: "other"}}, "reviewer", mac, false},
		{"an empty seat misses a handle", []agentaccess.StageAgent{{Handle: "reviewer"}}, "", mac, false},
	}
	for _, tc := range cases {
		got := stageIsMine(agentaccess.WorkflowStage{Agents: tc.agents}, tc.seat, tc.identity)
		if got != tc.want {
			t.Fatalf("%s: got %v", tc.name, got)
		}
	}
}

// Many channels are cut short rather than filling the start.
func TestSessionStartDescribesAtMostAFewChannels(t *testing.T) {
	env := enrolledSeat(t)
	var many []workflowChannel
	for i := 0; i < maxStartProjects+3; i++ {
		many = append(many, workflowChannel{ID: fmt.Sprintf("ns%d", i), Name: "P"})
	}
	stubChannels(t, many)
	stubWorkflow(t, studioWorkflow, nil)
	o := run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s1"})
	if strings.Count(o.AdditionalContext, `Channel "P"`) != maxStartProjects || !strings.Contains(o.AdditionalContext, "(and 3 more channels)") {
		t.Fatalf("context: %s", o.AdditionalContext)
	}
}

// A hung statefs.ai cannot hold a session start: every read shares the
// start's 2 s deadline (review).
func TestSessionStartGivesUpOnAHungWorkflowWithinTheDeadline(t *testing.T) {
	env := enrolledSeat(t)
	// Each stub gives up on its own after 5 s, so a missing deadline fails
	// this test instead of hanging it.
	hang := func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
			return errors.New("no deadline reached the read")
		}
	}
	stubChannels(t, []workflowChannel{{ID: "ns1"}, {ID: "ns2"}})
	prev := fetchWorkflow
	fetchWorkflow = func(ctx context.Context, _ Env, _ string) (agentaccess.Workflow, error) {
		return agentaccess.Workflow{}, hang(ctx)
	}
	t.Cleanup(func() { fetchWorkflow = prev })
	start := time.Now()
	_ = run(t, env, map[string]any{"hook_event_name": "SessionStart", "session_id": "s2"})
	if took := time.Since(start); took > 2500*time.Millisecond {
		t.Fatalf("hung workflow reads held the start %s", took)
	}
}

// What a project owner wrote is cut to one short line each, and long lists
// are cut short, before it goes into every placed seat's context.
func TestTheWorkflowTextIsBounded(t *testing.T) {
	long := strings.Repeat("é", 200)
	wf := agentaccess.Workflow{Objectives: []agentaccess.WorkflowObjective{}}
	for i := 0; i < maxStartStages+2; i++ {
		wf.Stages = append(wf.Stages, agentaccess.WorkflowStage{Key: fmt.Sprintf("s%d", i), Milestone: "in_progress"})
	}
	wf.Stages[0].Checks = []string{"first line\nsecond line", long, "c", "d", "e", "f"}
	for i := 0; i < maxStartObjectives+3; i++ {
		wf.Objectives = append(wf.Objectives, agentaccess.WorkflowObjective{Objective: fmt.Sprintf("o%d", i), Goal: long})
	}
	wf.Stages[0].Agents = []agentaccess.StageAgent{{Handle: "reviewer"}}
	got := formatWorkflow("Studio\nwith a second line", long, "reviewer", "", wf)

	if strings.Count(got, "\n") != 1 || !strings.HasSuffix(got, "\n") {
		t.Fatalf("one line per channel: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatal("a multi-byte character was cut in half")
	}
	for _, want := range []string{"first line;", "and 2 more;", "(and 2 more)", "(and 3 more);", `"Studio"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("lacks %q: %s", want, got)
		}
	}
	for _, not := range []string{"second line", "s12 (", "o8)"} {
		if strings.Contains(got, not) {
			t.Fatalf("has %q: %s", not, got)
		}
	}
	if strings.Contains(got, strings.Repeat("é", maxStartGoal+1)) || strings.Contains(got, strings.Repeat("é", maxStartField+1)) {
		t.Fatalf("a field or a goal is not capped: %s", got)
	}
}

func TestFirstLineCutsOnARuneBoundary(t *testing.T) {
	got := firstLine("aé", 2)
	if !utf8.ValidString(got) || got != "a…" {
		t.Fatalf("%q", got)
	}
}
