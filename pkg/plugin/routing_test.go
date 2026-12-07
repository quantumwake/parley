package plugin

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/agentaccess"
	"github.com/quantumwake/parley/pkg/conversation"
)

func routedWorkflow(agents ...agentaccess.StageAgent) agentaccess.Workflow {
	return agentaccess.Workflow{Stages: []agentaccess.WorkflowStage{
		{Key: "build", Milestone: "in_progress"},
		{Key: "review", Milestone: "ready", Agents: agents},
		// Work leaves review for deploy, so review is not the last stage:
		// the last stage has no gate (design 08).
		{Key: "deploy", Milestone: "done"},
	}}
}

func lastPost(t *testing.T, env Env) (to string, cc []string) {
	t.Helper()
	return lastPostIn(t, env, "issues")
}

func lastPostIn(t *testing.T, env Env, name string) (to string, cc []string) {
	t.Helper()
	for e, err := range conversation.Attach(mustStore(t, env), mustID(t, env, name)).Scan(context.Background(), 0, 0) {
		if err == nil && e.IsPost() {
			to, cc = e.To, e.CC
		}
	}
	return to, cc
}

// A request on a stage that names nobody goes to the agents placed on that
// stage, and wakes them; everyone else still sees it.
func TestARequestOnAStageGoesToItsAgents(t *testing.T) {
	a, b, o := workSessions(t)
	handle(t, a, "triager")
	handle(t, b, "reviewer")
	stubWorkflow(t, routedWorkflow(agentaccess.StageAgent{Identity: authorOf(b), Handle: "reviewer"}, agentaccess.StageAgent{Identity: authorOf(o)}), nil)
	InjectHold(context.Background(), b)
	InjectHold(context.Background(), o)

	var out bytes.Buffer
	if err := Post(context.Background(), a, "issues", "request", "review the roster", "", "", nil, &out, WithStage("review", "")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "routed to stage review: reviewer, "+authorOf(o)) {
		t.Fatalf("the poster is told who it went to: %q", out.String())
	}
	if to, cc := lastPost(t, a); to != "reviewer" || len(cc) != 1 || cc[0] != authorOf(o) {
		t.Fatalf("addressed to %q cc %v", to, cc)
	}
	if _, hold := InjectHold(context.Background(), b); !hold {
		t.Fatal("the stage's handle is woken")
	}
	if _, hold := InjectHold(context.Background(), o); !hold {
		t.Fatal("the stage's identity is woken")
	}
}

// The poster is not routed to themselves, an explicit --to or an @ wins,
// and only requests are routed.
func TestRoutingLeavesOtherPostsAlone(t *testing.T) {
	a, _, _ := workSessions(t)
	handle(t, a, "reviewer")
	stubWorkflow(t, routedWorkflow(agentaccess.StageAgent{Identity: authorOf(a), Handle: "reviewer"}, agentaccess.StageAgent{Identity: "mac-2", Handle: "Reviewer"}, agentaccess.StageAgent{Identity: "mac-3"}), nil)

	var out bytes.Buffer
	if err := Post(context.Background(), a, "issues", "request", "x", "", "", nil, &out, WithStage("review", "studio")); err != nil {
		t.Fatal(err)
	}
	if to, cc := lastPost(t, a); to != "mac-3" || len(cc) != 0 {
		t.Fatalf("the poster's own handle, in any case, is left out: %q %v", to, cc)
	}

	if err := Post(context.Background(), a, "issues", "request", "x", "triager", "", nil, &out, WithStage("review", "studio")); err != nil {
		t.Fatal(err)
	}
	if to, _ := lastPost(t, a); to != "triager" {
		t.Fatalf("an explicit --to wins: %q", to)
	}

	if err := Post(context.Background(), a, "issues", "request", "@closer please", "", "", nil, &out, WithStage("review", "studio")); err != nil {
		t.Fatal(err)
	}
	if to, _ := lastPost(t, a); to != "closer" {
		t.Fatalf("an @ in the text wins: %q", to)
	}

	claim, _ := post(t, a, "claim", "mine", "", WithSubject("s"), WithStage("review", "studio"))
	_ = claim
	if to, _ := lastPost(t, a); to != "" {
		t.Fatalf("a claim is not routed: %q", to)
	}
}

// No workflow, an unknown stage, or a down API posts it unaddressed.
func TestRoutingWithoutAWorkflowPostsUnaddressed(t *testing.T) {
	a, _, _ := workSessions(t)
	for _, tc := range []struct {
		wf    agentaccess.Workflow
		err   error
		stage string
	}{
		{agentaccess.Workflow{}, agentaccess.ErrNoWorkflow, "review"},
		{agentaccess.Workflow{}, errors.New("statefs.ai is unavailable"), "review"},
		{routedWorkflow(agentaccess.StageAgent{Identity: "mac-3"}), nil, "deploy"},
	} {
		stubWorkflow(t, tc.wf, tc.err)
		var out bytes.Buffer
		if err := Post(context.Background(), a, "issues", "request", "x", "", "", nil, &out, WithStage(tc.stage, "studio")); err != nil {
			t.Fatal(err)
		}
		if to, _ := lastPost(t, a); to != "" || strings.Contains(out.String(), "routed") {
			t.Fatalf("%v: posted to %q: %s", tc.err, to, out.String())
		}
	}
}

// The poster is left out by identity as well as by handle; the same seat
// placed twice is addressed once; and a post that already copies someone
// is not rerouted (review).
func TestRoutingSkipsThePosterDedupsAndKeepsAnExplicitCC(t *testing.T) {
	a, _, _ := workSessions(t)
	handle(t, a, "triager")
	stubWorkflow(t, routedWorkflow(
		agentaccess.StageAgent{Identity: authorOf(a)},
		agentaccess.StageAgent{Identity: "mac-2", Handle: "reviewer"},
		agentaccess.StageAgent{Identity: "mac-3", Handle: "Reviewer"},
		agentaccess.StageAgent{Identity: "mac-4"},
	), nil)

	var out bytes.Buffer
	if err := Post(context.Background(), a, "issues", "request", "x", "", "", nil, &out, WithStage("review", "studio")); err != nil {
		t.Fatal(err)
	}
	to, cc := lastPost(t, a)
	if to != "reviewer" || len(cc) != 1 || cc[0] != "mac-4" {
		t.Fatalf("the poster's own identity is left out and one handle is addressed once: to %q cc %v", to, cc)
	}

	if err := Post(context.Background(), a, "issues", "request", "x @closer and @security", "", "", nil, &out, WithStage("review", "studio")); err != nil {
		t.Fatal(err)
	}
	if to, cc := lastPost(t, a); to != "closer" || len(cc) != 1 || cc[0] != "security" {
		t.Fatalf("named recipients are kept as named: to %q cc %v", to, cc)
	}
}

// Routing and the move gate read the workflow of the conversation posted
// in. Channel A's review goes to reviewer and is Ready, so leaving it
// needs a pass; entering it does not. Channel B's review goes to closer
// and is in progress, so leaving it is free. A stub that ignores the
// namespace, or a call that passes "", fails this (review).
func TestRoutingAndTheGateReadTheChannelsOwnWorkflow(t *testing.T) {
	statefsAIOn(t)
	a, b, _ := workSessions(t)
	handle(t, a, "triager")
	handle(t, b, "reviewer")
	var sink bytes.Buffer
	if err := CreateShared(context.Background(), a, "design", "", nil, &sink); err != nil {
		t.Fatal(err)
	}
	if err := Join(context.Background(), a, "design", "full", "all", "", &sink); err != nil {
		t.Fatal(err)
	}
	idA, idB := mustID(t, a, "issues"), mustID(t, a, "design")
	if idA == "" || idB == "" || idA == idB {
		t.Fatalf("two channels: %q %q", idA, idB)
	}

	channelA := routedWorkflow(agentaccess.StageAgent{Handle: "reviewer", Identity: authorOf(b)})
	channelB := agentaccess.Workflow{Stages: []agentaccess.WorkflowStage{
		{Key: "build", Milestone: "in_progress"},
		{Key: "review", Milestone: "in_progress", Agents: []agentaccess.StageAgent{{Handle: "closer"}}},
	}}
	var seen []string
	prev := fetchWorkflow
	fetchWorkflow = func(_ context.Context, _ Env, ns string) (agentaccess.Workflow, error) {
		seen = append(seen, ns)
		switch ns {
		case idA:
			return channelA, nil
		case idB:
			return channelB, nil
		default:
			return agentaccess.Workflow{}, errors.New("workflow read for " + ns)
		}
	}
	t.Cleanup(func() { fetchWorkflow = prev })

	var out bytes.Buffer
	if err := Post(context.Background(), a, "issues", "request", "review the roster", "", "", nil, &out, WithStage("review", "")); err != nil {
		t.Fatal(err)
	}
	if to, _ := lastPost(t, a); to != "reviewer" {
		t.Fatalf("channel A routes by its own workflow: %q", to)
	}
	if err := Post(context.Background(), a, "design", "request", "review the other roster", "", "", nil, &out, WithStage("review", "")); err != nil {
		t.Fatal(err)
	}
	if to, _ := lastPostIn(t, a, "design"); to != "closer" {
		t.Fatalf("channel B routes by its own workflow: %q", to)
	}

	reqA, _ := post(t, a, "request", "work on A", "", WithStage("build", ""))
	claimA, _ := post(t, a, "claim", "mine", reqA, WithStage("build", ""))
	if err := Post(context.Background(), a, "issues", "move", "to review", "", claimA, nil, &out, WithStage("review", "")); err != nil {
		t.Fatalf("entering A's review is free: %v", err)
	}
	if err := Post(context.Background(), a, "issues", "move", "to deploy", "", claimA, nil, &out, WithStage("deploy", "")); err == nil || !strings.Contains(err.Error(), "refused: no independent pass") {
		t.Fatalf("leaving A's review needs a pass: %v", err)
	}

	out.Reset()
	if err := Post(context.Background(), a, "design", "request", "work on B", "", "", nil, &out, WithStage("review", "")); err != nil {
		t.Fatal(err)
	}
	reqB := eventIDRe.FindStringSubmatch(out.String())
	if reqB == nil {
		t.Fatalf("no event id in %q", out.String())
	}
	out.Reset()
	if err := Post(context.Background(), a, "design", "claim", "mine", "", reqB[1], nil, &out, WithStage("review", "")); err != nil {
		t.Fatal(err)
	}
	claimB := eventIDRe.FindStringSubmatch(out.String())
	if claimB == nil {
		t.Fatalf("no claim id in %q", out.String())
	}
	if err := Post(context.Background(), a, "design", "move", "to build", "", claimB[1], nil, &out, WithStage("build", "")); err != nil {
		t.Fatalf("B's review is in progress, so leaving it is free and A's ready gate must not apply: %v", err)
	}

	if len(seen) == 0 {
		t.Fatal("no workflow was read")
	}
	for _, ns := range seen {
		if ns != idA && ns != idB {
			t.Fatalf("workflow read by %q, want channel %s or %s", ns, idA, idB)
		}
	}
}

// Routing reads only To: whoever a post names, the first is To and the rest
// CC, so a post with a CC always has a To.
func TestANamedPostAlwaysHasATo(t *testing.T) {
	for _, tc := range []struct{ explicit, text string }{
		{"", "@closer and @security"},
		{"", "cc @security only"},
		{"triager", "and @security"},
	} {
		to, cc := SplitRecipients([]string{tc.explicit}, tc.text)
		if to == "" && len(cc) > 0 {
			t.Fatalf("%q %q: cc %v with no to", tc.explicit, tc.text, cc)
		}
	}
}
