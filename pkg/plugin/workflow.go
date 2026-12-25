package plugin

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/agentaccess"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// fetchWorkflow is the API read of a project's workflow. Tests replace it.
var fetchWorkflow = fetchWorkflowFromAPI

// workflowTimeout bounds the read a move makes before it is posted.
var workflowTimeout = 3 * time.Second

// ErrStatefsAIOff is a statefs.ai call in a profile that has no statefs_ai
// block: nothing was sent.
var ErrStatefsAIOff = errors.New("statefs.ai is not enabled for this profile")

// statefsAIBase is the statefs.ai API env may talk to, or "" when it may
// not talk to statefs.ai at all. Legacy uses STATEFS_AI_APP or the
// config's statefs_ai and has no default; a named profile talks to
// statefs.ai only when its profile.json has a statefs_ai block.
func statefsAIBase(env Env) string {
	if env.Profile.Named() || env.Refused != nil {
		return env.StatefsAI
	}

	if env.StatefsAI != "" {
		return env.StatefsAI
	}

	return agentaccess.Base()
}

// presenceOn reports whether env sends presence pings.
func presenceOn(env Env) bool {
	if statefsAIBase(env) == "" {
		return false
	}

	return !env.Profile.Named() || env.Presence
}

// agentClient signs this machine's identity in to statefs.ai's agent
// routes. The caller's context bounds every call; timeout is a backstop.
// It is the one place a statefs.ai client is built, so the profile's
// switch, the identity check and the network fence are all applied here.
func agentClient(env Env, timeout time.Duration) (*agentaccess.Client, error) {
	base := statefsAIBase(env)
	if base == "" || UsesOIDC(env) {
		return nil, ErrStatefsAIOff
	}

	if err := IdentityFits(env); err != nil {
		return nil, err
	}

	path := env.IdentityPath
	if path == "" {
		path = identityfile.DefaultPath()
	}
	f, err := identityfile.Read(path)
	if err != nil {
		return nil, err
	}
	key, err := f.Private()
	if err != nil {
		return nil, err
	}
	return &agentaccess.Client{
		Base: base, Username: f.Username, Key: key,
		HTTP:      env.HTTPClient(timeout),
		UserAgent: UserAgent(),
		CacheDir:  tokenRoot(env),
	}, nil
}

func fetchWorkflowFromAPI(ctx context.Context, env Env, project string) (agentaccess.Workflow, error) {
	c, err := agentClient(env, 10*time.Second)
	if err != nil {
		return agentaccess.Workflow{}, err
	}
	return c.Workflow(ctx, project)
}

// workflowChannel is one channel whose workflow session start may read.
type workflowChannel struct {
	ID, Name string
}

// grantedChannels is the list session start and `parley arm` join from:
// GET /agent/channels, the channels this identity holds.
// An older server without the route answers agentaccess.ErrNoChannels,
// which joins nothing and is not logged. Tests replace it.
var grantedChannels = func(ctx context.Context, env Env) ([]agentaccess.AgentChannel, error) {
	c, err := agentClient(env, 10*time.Second)
	if err != nil {
		return nil, err
	}
	return c.Channels(ctx, seatSession(env))
}

// followedForWorkflow is the channels this session already follows. Tests
// replace it.
var followedForWorkflow = func(env Env) []workflowChannel {
	var out []workflowChannel
	for _, s := range Subscriptions(env) {
		id := strings.TrimSpace(s.ID)
		if id == "" {
			continue
		}
		out = append(out, workflowChannel{ID: id, Name: s.Name})
	}
	return out
}

// Session start describes at most this much of what project owners wrote:
// it goes into every placed seat's context.
const (
	maxStartProjects   = 5
	maxStartStages     = 12
	maxStartObjectives = 8
	maxStartChecks     = 4
	maxStartField      = 80 // a key, a milestone, a channel, a check, a name
	maxStartGoal       = 120
)

// workflowContext is, for each channel this session follows, that channel's
// stages and the objectives on it. The channel is the board: a stage needs
// no --project. Read once at session start. No follows, a 404 or a down API
// adds nothing. Channels the identity is granted but does not yet follow
// are joined only when grantedChannels returns them.
func workflowContext(ctx context.Context, env Env) string {
	session := seatSession(env)
	if session == "" || statefsAIBase(env) == "" {
		return ""
	}
	joined := joinGranted(ctx, env)
	joinedLine := ""
	if len(joined) > 0 {
		joinedLine = "Joined this session to the channels it was granted: " + plainLine(strings.Join(joined, ", ")) + "."
		switch {
		case WaitLive(env), onKas(): // kas starts no wait (kasWaitAdvice)
		case rewakeShell(env):
			if !rewakeArmed(env) {
				joinedLine += " To be woken when someone posts in them, run `parley arm` once; parley's hook listens from then on."
			}
		default:
			joinedLine += fmt.Sprintf(" Start listening on them now: run `%s` as a tracked background task%s.", WaitCommandFor("parley", OnClaude()), bashTimeout(OnClaude()))
		}
		joinedLine += "\n"
	}
	channels := followedForWorkflow(env)
	if len(channels) == 0 {
		if joinedLine != "" {
			return "\nWorkflow:\n" + joinedLine
		}
		return ""
	}

	var b strings.Builder
	described := 0
	for i, ch := range channels {
		if described == maxStartProjects {
			fmt.Fprintf(&b, "(and %d more channels)\n", len(channels)-i)
			break
		}
		wf, err := fetchWorkflow(ctx, env, ch.ID)
		if err != nil {
			if !errors.Is(err, agentaccess.ErrNoWorkflow) {
				logLine(env, "workflow", err.Error())
			}
			continue
		}
		b.WriteString(formatWorkflow(ch.Name, ch.ID, session, authorOf(env), wf))
		described++
	}
	b.WriteString(joinedLine)
	if b.Len() == 0 {
		return ""
	}
	return "\nWorkflow:\n" + b.String()
}

// stageIsMine reports that this seat is placed on the stage. A placement
// with a handle matches that handle only. A placement with no handle
// covers every seat of that identity. identity is the enrolled
// identity's username (authorOf).
func stageIsMine(s agentaccess.WorkflowStage, seat, identity string) bool {
	for _, a := range s.Agents {
		if h := strings.TrimSpace(a.Handle); h != "" {
			if seat != "" && strings.EqualFold(h, seat) {
				return true
			}
			continue
		}
		if identity != "" && strings.EqualFold(strings.TrimSpace(a.Identity), identity) {
			return true
		}
	}
	return false
}

func formatWorkflow(name, id, seat, identity string, wf agentaccess.Workflow) string {
	field := func(s string) string { return plainLine(firstLine(s, maxStartField)) }
	label := field(name)
	if label == "" {
		label = field(id)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Channel %s.", strconv.Quote(label))
	if c := field(id); c != "" && c != label {
		fmt.Fprintf(&b, " Namespace %s.", c)
	}
	b.WriteString(" Stages, in order:")
	for i, s := range wf.Stages {
		if i == maxStartStages {
			fmt.Fprintf(&b, " (and %d more)", len(wf.Stages)-i)
			break
		}
		mine := ""
		if stageIsMine(s, seat, identity) {
			mine = ", yours"
		}
		fmt.Fprintf(&b, " %s (%s%s)", field(s.Key), field(s.Milestone), mine)
		if len(s.Checks) > 0 && stageIsMine(s, seat, identity) {
			var checks []string
			for j, c := range s.Checks {
				if j == maxStartChecks {
					checks = append(checks, fmt.Sprintf("and %d more", len(s.Checks)-j))
					break
				}
				checks = append(checks, field(c))
			}
			fmt.Fprintf(&b, " checks: %s;", strings.Join(checks, "; "))
		}
	}
	b.WriteString(".")
	if len(wf.Objectives) > 0 {
		b.WriteString(" Objectives:")
		for i, o := range wf.Objectives {
			if i == maxStartObjectives {
				fmt.Fprintf(&b, " (and %d more);", len(wf.Objectives)-i)
				break
			}
			fmt.Fprintf(&b, " %s (--objective %s);", plainLine(firstLine(o.Goal, maxStartGoal)), field(o.EventID()))
		}
	}
	b.WriteString(" A move out of a ready stage needs an assessment on your claim from another session; out of approved, from an approver.\n")
	return b.String()
}

// workflowGate is what leaving stage must satisfy, read from the channel's
// workflow. No workflow, an unknown stage or an unreachable API checks
// nothing here: the board refuses the move server-side.
func workflowGate(ctx context.Context, env Env, namespace, stage string) moveGate {
	if statefsAIBase(env) == "" {
		return moveGate{}
	}

	ctx, cancel := context.WithTimeout(ctx, workflowTimeout)
	defer cancel()
	wf, err := fetchWorkflow(ctx, env, namespace)
	if err != nil {
		if !errors.Is(err, agentaccess.ErrNoWorkflow) {
			logLine(env, "workflow", err.Error())
		}
		return moveGate{}
	}

	return gateOf(wf, stage)
}

// gateOf is what leaving stage must satisfy under wf; zero for a stage wf
// doesn't list.
func gateOf(wf agentaccess.Workflow, stage string) moveGate {
	for i, s := range wf.Stages {
		if s.Key == stage {
			return moveGate{Milestone: strings.TrimSpace(s.Milestone), Gate: strings.TrimSpace(s.Gate), Approvers: stageApprovers(wf, s), Poster: s.Poster, Last: i == len(wf.Stages)-1}
		}
	}

	return moveGate{}
}

// stageApprovers is who approves a move out of s: its own list when the
// stage names one (even an empty one), otherwise the workflow's.
func stageApprovers(wf agentaccess.Workflow, s agentaccess.WorkflowStage) []string {
	if s.Approvers != nil {
		return s.Approvers
	}

	return wf.Approvers
}

// stageRecipients are the agents a request on stage is routed to: the
// seats placed on that stage in the channel's workflow, minus the poster.
// No workflow, an unknown stage or a down API routes nowhere; the post is
// still posted, unaddressed.
func stageRecipients(ctx context.Context, env Env, namespace, stage, me, myHandle string) []string {
	if statefsAIBase(env) == "" {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, workflowTimeout)
	defer cancel()
	wf, err := fetchWorkflow(ctx, env, namespace)
	if err != nil {
		if !errors.Is(err, agentaccess.ErrNoWorkflow) {
			logLine(env, "workflow", err.Error())
		}
		return nil
	}

	var out []string
	seen := map[string]bool{}
	for _, s := range wf.Stages {
		if s.Key != stage {
			continue
		}
		for _, a := range s.Agents {
			addr := a.Address()
			key := strings.ToLower(addr)
			if addr == "" || seen[key] || strings.EqualFold(addr, me) || (myHandle != "" && strings.EqualFold(addr, myHandle)) {
				continue
			}
			seen[key] = true
			out = append(out, addr)
		}
	}
	return out
}
