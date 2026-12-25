package seattest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/seat"
)

// Conformance is what every Driver does. on gives the Driver, whose agent
// follows the Script, and a Spec in a new folder; ungated gives the same with
// parley's gate off.
func Conformance(t *testing.T, on, ungated func(t *testing.T) (seat.Driver, seat.Spec)) {
	ctx := context.Background()
	start := func(t *testing.T) (seat.Driver, seat.Spec, seat.Run) {
		t.Helper()
		d, spec := on(t)
		r, err := d.Start(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = r.Stop() })
		return d, spec, r
	}
	says := func(t *testing.T, r seat.Run, prompt, want string) {
		t.Helper()
		if turn, err := r.Prompt(ctx, prompt); err != nil || turn.Text != want || turn.Failure != "" {
			t.Fatalf("%q: %+v, %v; want %q", prompt, turn, err, want)
		}
	}
	gone := func(t *testing.T, r seat.Run) {
		t.Helper()
		select {
		case <-r.Done():
		default:
			t.Error("the agent runs on")
		}
	}

	t.Run("it wakes, stops and resumes with its context", func(t *testing.T) {
		d, spec, r := start(t)
		if spec.SessionID != "" && r.SessionID() == "" {
			t.Error("no session id")
		}

		says(t, r, "one", "got one")
		time.Sleep(20 * time.Millisecond)
		says(t, r, "two", "got two")
		if err := r.Stop(); err != nil {
			t.Fatal(err)
		}

		gone(t, r)
		if err := r.Err(); err != nil {
			t.Errorf("a stop is no failure: %v", err)
		}

		if _, err := r.Prompt(ctx, "three"); !errors.Is(err, seat.ErrEnded) {
			t.Errorf("a prompt to a stopped agent: %v", err)
		}

		spec.SessionID = r.SessionID()
		again, err := d.Resume(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = again.Stop() })
		if again.SessionID() != r.SessionID() {
			t.Errorf("session %q, was %q", again.SessionID(), r.SessionID())
		}

		says(t, again, History, "one two")
	})

	t.Run("one prompt at a time, and an interrupt ends a turn", func(t *testing.T) {
		_, _, r := start(t)
		hung, cancel := context.WithCancel(ctx)
		defer cancel()
		first := make(chan error, 1)
		go func() { _, err := r.Prompt(hung, Hang); first <- err }()
		time.Sleep(300 * time.Millisecond)
		if _, err := r.Prompt(ctx, "two"); !errors.Is(err, seat.ErrBusy) {
			t.Errorf("a second prompt in a turn: %v", err)
		}

		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Errorf("the interrupted prompt: %v", err)
		}

		says(t, r, "three", "got three")
	})

	t.Run("one that ignores an interrupt is stopped", func(t *testing.T) {
		_, _, r := start(t)
		short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		if _, err := r.Prompt(short, Deaf); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("it says %v", err)
		}

		gone(t, r)
	})

	t.Run("a turn that fails says why, and the next one goes on", func(t *testing.T) {
		_, _, r := start(t)
		if turn, err := r.Prompt(ctx, Fail); err != nil || !strings.Contains(turn.Failure, "not logged in") || turn.Text != "" {
			t.Errorf("%+v, %v", turn, err)
		}

		says(t, r, "one", "got one")
	})

	t.Run("one that ends in a turn says why", func(t *testing.T) {
		_, _, r := start(t)
		if _, err := r.Prompt(ctx, Crash); !errors.Is(err, seat.ErrEnded) || !strings.Contains(err.Error(), "out of luck") {
			t.Errorf("it says %v", err)
		}

		<-r.Done()
	})

	t.Run("nobody allows a tool", func(t *testing.T) {
		_, _, r := start(t)
		if turn, err := r.Prompt(ctx, AskUser); err != nil || !slices.Equal(turn.Refused, []string{"rm -r x"}) {
			t.Errorf("%+v, %v", turn, err)
		}

		if turn, _ := r.Prompt(ctx, "one"); len(turn.Refused) != 0 {
			t.Errorf("the next turn has it still: %+v", turn)
		}
	})

	t.Run("no session to resume", func(t *testing.T) {
		d, spec := on(t)
		for _, id := range []string{"", "11111111-0000-4000-8000-000000000000"} {
			spec.SessionID = id
			r, err := d.Resume(ctx, spec)
			if err == nil { // some say it with their exit
				_, err = r.Prompt(ctx, "one")
				_ = r.Stop()
			}

			if err == nil {
				t.Errorf("it resumed %q", id)
			}
		}
	})

	t.Run("it sees whether the gate runs", func(t *testing.T) {
		d, spec := on(t)
		if err := d.CheckGate(ctx, spec); err != nil {
			t.Errorf("the gate runs: %v", err)
		}

		d, spec = ungated(t)
		if err := d.CheckGate(ctx, spec); !errors.Is(err, seat.ErrNoGate) {
			t.Errorf("no gate runs: %v", err)
		}
	})
}
