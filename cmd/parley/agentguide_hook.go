package main

// agentguide_hook.go — the one place where the accounts guide makes or finds
// an agent for a person whose sign-in is not kept on this machine.
//
// Problem: "Make an agent" and "Use an agent you have" act with a person's
// sign-in. A machine where nobody stays signed in (only agent keys, or a
// profile that signed out) has none to act with.
//
// Decision: the guide calls newAgentWithoutKeptSignIn then, and nothing else
// does. For a new agent it first asks if this machine keeps the person's
// sign-in. No: the sign-in is only to make the agent's key, and is not kept
// (agentonce.go, the same steps as `parley login`). Yes, and for an agent
// they have: it signs the person in with a profile that is kept (a new one
// when there is none), then the seat guide makes the agent, or uses one of
// theirs.

import (
	"context"
	"io"

	"github.com/quantumwake/parley/pkg/plugin"
)

// newAgentWithoutKeptSignIn makes a new agent (way signInAgent), or uses one
// of the person's (signInAttach), when no sign-in is kept on this machine.
// p asks; its path is the guide's header so far.
func newAgentWithoutKeptSignIn(ctx context.Context, p *prompt, out io.Writer, way signInWay) error {
	given := seatAnswers{way: way}
	if way == signInAgent {
		env := plugin.EnvFromProcess()
		once := onceAsk{env: env, p: p, out: out, given: given, req: onceHere(env, AgentOnce{})}
		if done, err := once.keep(ctx); done || err != nil {
			return err
		}
	}

	list := people(plugin.Machine(), false) // a person's profiles, signed out
	switch len(list) {
	case 0:
		return guideNewProfile(ctx, p, out, given)
	case 1:
		return loginGuidedFor(ctx, p, out, list[0].Name, given)
	}

	i, err := pickProfile(p, "Which of your sign-ins makes the agent? You sign in with it first; the agent then gets a profile of its own here.", list)
	if err != nil {
		return err
	}

	return loginGuidedFor(ctx, p, out, list[i].Name, given)
}

// loginGuidedFor signs in with the profile name, then the seat guide.
func loginGuidedFor(ctx context.Context, p *prompt, out io.Writer, name string, given seatAnswers) error {
	env := useProfile(p, name)
	env, err := signedIn(ctx, env, p, out)
	if err != nil {
		return err
	}

	return seatGuide{env: env, p: p, out: out, given: given}.run(ctx)
}
