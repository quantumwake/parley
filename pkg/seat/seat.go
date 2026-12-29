// Package seat runs an agent that has no terminal. parley starts it, wakes it
// for a post, stops it, and resumes it with its context.
//
// Driver hides how a harness is spoken to. Rules says which post wakes an
// agent. Runner joins the two: it gives an agent one post after another, and
// keeps a Record so that a post is neither lost nor given twice when parley
// itself is stopped.
//
// The harness is the user's own program with the user's own login. This
// package holds no credential, and passes none on. A session that a person
// opened in a terminal belongs to that terminal, and no Driver reaches it.
package seat

import (
	"context"
	"errors"
	"io"
)

var (
	// ErrBusy: the agent is in a turn. A prompt waits for its end.
	ErrBusy = errors.New("seat: the agent is in a turn")
	// ErrEnded: the agent's process is gone. Resume starts it again.
	ErrEnded = errors.New("seat: the agent has ended")
	// ErrCannotResume: the harness does not reload a session.
	ErrCannotResume = errors.New("seat: this harness cannot resume a session")
	// ErrNoGate: parley's gate does not run in this harness, so nothing would
	// stop a command that needs the approval of a person.
	ErrNoGate = errors.New("seat: parley's gate does not run in this harness")
)

// Spec is the agent to start.
type Spec struct {
	// SessionID names the session. Resume needs it. Start gives it to a
	// harness that lets its client choose; another one makes its own, which
	// Run.SessionID answers.
	SessionID string
	Dir       string // the agent works here; absolute
	Model     string // "" is the harness's own choice
	Brief     string // what the user started the agent for: a part of its system prompt
	// Commands are what the agent may run, each exactly as it is here.
	Commands []string
	// Parley is this parley's file: it guards the harness and checks its tools.
	Parley string
	// State is a folder for the driver, of this agent alone. The agent cannot
	// write there.
	State string
	// Env is the whole environment. The caller takes out what names its own
	// session, or the agent would pass for that one.
	Env []string
	Log io.Writer // gets the harness's stderr; nil drops it
}

// Turn is what one prompt came to.
type Turn struct {
	Text string // what the agent said last
	// Failure is why the turn did not end as the agent meant it to, in the
	// harness's words: a refusal, a limit, a login. "" is a turn that did.
	Failure string
	// Refused are the names of the tools that the agent wanted and that need a
	// person. The input of a tool stays out: it can hold a secret.
	Refused []string
}

// Run is an agent that runs. It is idle between turns, at no cost.
type Run interface {
	SessionID() string
	// Prompt gives the agent one message and answers when its turn has ended.
	// It wakes an idle agent. When ctx ends, the turn is interrupted; an agent
	// that does not stop its turn is stopped itself.
	Prompt(ctx context.Context, text string) (Turn, error)
	// Done is closed when the process is gone; Err is why, nil after Stop.
	Done() <-chan struct{}
	Err() error
	// Stop ends the process and all that it started, and waits for that. The
	// session stays: Resume goes on with it.
	Stop() error
}

// Driver starts agents of one harness. Nobody is there to answer the agent:
// whatever would ask a person for permission is refused.
type Driver interface {
	Name() string
	// CheckGate is nil when parley's gate runs before each command of an agent
	// that spec starts, and wraps ErrNoGate when it does not. It looks at the
	// harness as it is now: a plugin can be switched off.
	CheckGate(ctx context.Context, spec Spec) error
	Start(ctx context.Context, spec Spec) (Run, error)
	Resume(ctx context.Context, spec Spec) (Run, error)
}
