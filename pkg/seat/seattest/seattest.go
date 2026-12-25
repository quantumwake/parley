// Package seattest has a Driver with no harness, and the tests that every
// Driver passes.
package seattest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/quantumwake/parley/pkg/seat"
)

// Fake is a Driver whose agents live in this process. Its sessions outlive
// its runs, as those of a harness do. An agent answers by the Script.
type Fake struct {
	NoGate bool
	Reply  func(prompt string) seat.Turn // nil is Script

	mu       sync.Mutex
	made     int
	sessions map[string][]string // the prompts that each one got
	running  int
	Tools    int // that ran and needed a person: always 0
}

// The prompts of the Script, which Conformance gives. To any other the agent
// says "got " and the prompt.
const (
	History = "history?"  // it says the prompts so far, one space between
	Hang    = "hang"      // a turn that ends only with an interrupt
	Deaf    = "deaf"      // a turn that also an interrupt does not end
	Fail    = "fail"      // the turn fails: not logged in
	Crash   = "crash"     // its process ends: out of luck
	AskUser = "ask first" // it wants a tool that needs a person
)

func (*Fake) Name() string { return "fake" }

func (f *Fake) CheckGate(context.Context, seat.Spec) error {
	if f.NoGate {
		return fmt.Errorf("fake: %w", seat.ErrNoGate)
	}

	return nil
}

func (f *Fake) Start(_ context.Context, spec seat.Spec) (seat.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sessions == nil {
		f.sessions = map[string][]string{}
	}

	f.made++
	id := spec.SessionID
	if id == "" {
		id = fmt.Sprintf("fake-%d", f.made)
	}

	if _, ok := f.sessions[id]; ok {
		return nil, fmt.Errorf("fake: the session %s is in use", id)
	}

	f.sessions[id] = []string{}
	return f.runLocked(id), nil
}

func (f *Fake) Resume(_ context.Context, spec seat.Spec) (seat.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sessions[spec.SessionID]; !ok {
		return nil, fmt.Errorf("fake: no session found: %q", spec.SessionID)
	}

	return f.runLocked(spec.SessionID), nil
}

func (f *Fake) runLocked(id string) seat.Run {
	f.running++
	return &fakeRun{f: f, id: id, done: make(chan struct{})}
}

// Running is how many agents run now.
func (f *Fake) Running() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.running
}

// Prompts are what the session got.
func (f *Fake) Prompts(session string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sessions[session])
}

// Has makes a Fake the seat.Transcript of its sessions.
func (f *Fake) Has(_ context.Context, text string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, prompts := range f.sessions {
		for _, p := range prompts {
			if strings.Contains(p, text) {
				return true, nil
			}
		}
	}

	return false, nil
}

type fakeRun struct {
	f    *Fake
	id   string
	done chan struct{}

	mu   sync.Mutex
	busy bool
	over bool
	err  error
}

func (r *fakeRun) SessionID() string     { return r.id }
func (r *fakeRun) Done() <-chan struct{} { return r.done }

func (r *fakeRun) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

func (r *fakeRun) Stop() error {
	r.end(nil)
	return nil
}

func (r *fakeRun) end(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.over {
		return
	}

	r.over, r.err = true, err
	r.f.mu.Lock()
	r.f.running--
	r.f.mu.Unlock()
	close(r.done)
}

func (r *fakeRun) begin() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.over && r.err != nil:
		return r.err
	case r.over:
		return seat.ErrEnded
	case r.busy:
		return seat.ErrBusy
	}

	r.busy = true
	return nil
}

func (r *fakeRun) Prompt(ctx context.Context, text string) (seat.Turn, error) {
	if err := r.begin(); err != nil {
		return seat.Turn{}, err
	}

	defer func() { r.mu.Lock(); r.busy = false; r.mu.Unlock() }()
	before := r.f.Prompts(r.id)
	r.f.mu.Lock()
	r.f.sessions[r.id] = append(r.f.sessions[r.id], text)
	r.f.mu.Unlock()
	switch text {
	case Hang, Deaf:
		select {
		case <-ctx.Done():
			if text == Deaf {
				r.end(nil)
			}

			return seat.Turn{}, ctx.Err()
		case <-r.done:
			return seat.Turn{}, seat.ErrEnded
		}
	case Crash:
		r.end(fmt.Errorf("%w: out of luck", seat.ErrEnded))
		return seat.Turn{}, r.Err()
	case History:
		return seat.Turn{Text: strings.Join(before, " ")}, nil
	}

	if r.f.Reply != nil {
		return r.f.Reply(text), nil
	}

	return Script(text), nil
}

// Script is what the agent of a test says to a prompt that ends.
func Script(prompt string) seat.Turn {
	switch prompt {
	case Fail:
		return seat.Turn{Failure: "not logged in"}
	case AskUser:
		return seat.Turn{Text: "I may not.", Refused: []string{"Bash"}}
	}

	return seat.Turn{Text: "got " + prompt}
}
