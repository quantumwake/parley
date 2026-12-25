// Package seat drives an agent that has no terminal: parley starts it, gives
// it one prompt after another, stops it, and resumes it with its context.
//
// Each harness speaks a protocol of its own. A Driver hides which: Claude
// drives `claude -p` over its JSON stream, and ACP drives every harness that
// speaks the Agent Client Protocol. A session that a person opened in a
// terminal belongs to that terminal, and no Driver reaches it.
//
// The harness is the user's own program with the user's own login. This
// package holds no credential, and passes none on.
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
)

// Spec is the agent to start.
type Spec struct {
	// SessionID names the session. Resume needs it. Start gives it to a
	// harness that lets its client choose; another one makes its own, which
	// Run.SessionID answers.
	SessionID string
	Dir       string // the agent works here; absolute
	Model     string // "" is the harness's own choice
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
	Start(ctx context.Context, spec Spec) (Run, error)
	Resume(ctx context.Context, spec Spec) (Run, error)
}
