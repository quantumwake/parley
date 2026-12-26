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

// Rig is a Driver on a harness whose agent follows the Script. It looks at the
// harness itself, and not at what the Driver says of it.
type Rig struct {
	Driver seat.Driver
	Spec   seat.Spec // in a new folder
	// Running is how many of its processes run, with all that they started.
	Running func() int
	// ToolRan says that the tool of AskUser did its work.
	ToolRan func() bool
}

// Conformance is what every Driver does. on gives a new Rig, and ungated one
// where parley's gate is off.
func Conformance(t *testing.T, on, ungated func(t *testing.T) Rig) {
	ctx := context.Background()
	start := func(t *testing.T) (Rig, seat.Run) {
		t.Helper()
		rig := on(t)
		r, err := rig.Driver.Start(ctx, rig.Spec)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = r.Stop() })
		return rig, r
	}
	says := func(t *testing.T, r seat.Run, prompt, want string) {
		t.Helper()
		if turn, err := r.Prompt(ctx, prompt); err != nil || turn.Text != want || turn.Failure != "" {
			t.Fatalf("%q: %+v, %v; want %q", prompt, turn, err, want)
		}
	}
	gone := func(t *testing.T, rig Rig, r seat.Run) {
		t.Helper()
		select {
		case <-r.Done():
		default:
			t.Error("Done is open")
		}

		if n := rig.Running(); n != 0 {
			t.Errorf("%d processes run on", n)
		}
	}

	t.Run("it wakes, stops and resumes with its context", func(t *testing.T) {
		rig, r := start(t)
		spec := rig.Spec
		if spec.SessionID != "" && r.SessionID() == "" {
			t.Error("no session id")
		}

		if rig.Running() == 0 {
			t.Error("the rig sees no process")
		}

		says(t, r, "one", "got one")
		time.Sleep(20 * time.Millisecond)
		says(t, r, "two", "got two")
		if err := r.Stop(); err != nil {
			t.Fatal(err)
		}

		gone(t, rig, r)
		if err := r.Err(); err != nil {
			t.Errorf("a stop is no failure: %v", err)
		}

		if _, err := r.Prompt(ctx, "three"); !errors.Is(err, seat.ErrEnded) {
			t.Errorf("a prompt to a stopped agent: %v", err)
		}

		spec.SessionID = r.SessionID()
		again, err := rig.Driver.Resume(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = again.Stop() })
		if again.SessionID() != r.SessionID() {
			t.Errorf("session %q, was %q", again.SessionID(), r.SessionID())
		}

		says(t, again, History, "one two")
	})

	t.Run("it resumes the session that it is asked for", func(t *testing.T) {
		rig, first := start(t)
		says(t, first, "one", "got one")
		_ = first.Stop()
		spec := rig.Spec
		if spec.SessionID != "" {
			spec.SessionID = "22222222-0000-4000-8000-000000000000"
		}

		second, err := rig.Driver.Start(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}

		says(t, second, "two", "got two")
		_ = second.Stop()
		spec.SessionID = first.SessionID()
		again, err := rig.Driver.Resume(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = again.Stop() })
		says(t, again, History, "one")
	})

	t.Run("one prompt at a time, and an interrupt ends a turn", func(t *testing.T) {
		_, r := start(t)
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
		rig, r := start(t)
		short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		if _, err := r.Prompt(short, Deaf); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("it says %v", err)
		}

		gone(t, rig, r)
	})

	t.Run("a turn that fails says why, and the next one goes on", func(t *testing.T) {
		_, r := start(t)
		if turn, err := r.Prompt(ctx, Fail); err != nil || !strings.Contains(turn.Failure, "not logged in") || turn.Text != "" {
			t.Errorf("%+v, %v", turn, err)
		}

		says(t, r, "one", "got one")
	})

	t.Run("one that ends in a turn says why", func(t *testing.T) {
		rig, r := start(t)
		if _, err := r.Prompt(ctx, Crash); !errors.Is(err, seat.ErrEnded) || !strings.Contains(err.Error(), "out of luck") {
			t.Errorf("it says %v", err)
		}

		<-r.Done()
		gone(t, rig, r)
	})

	t.Run("nobody allows a tool", func(t *testing.T) {
		rig, r := start(t)
		if turn, err := r.Prompt(ctx, AskUser); err != nil || !slices.Equal(turn.Refused, []string{"Bash"}) {
			t.Errorf("%+v, %v", turn, err)
		}

		if rig.ToolRan() {
			t.Error("the tool ran, whatever the driver says")
		}

		if turn, _ := r.Prompt(ctx, "one"); len(turn.Refused) != 0 {
			t.Errorf("the next turn has it still: %+v", turn)
		}
	})

	t.Run("no session to resume", func(t *testing.T) {
		rig := on(t)
		d, spec := rig.Driver, rig.Spec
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
		rig := on(t)
		if err := rig.Driver.CheckGate(ctx, rig.Spec); err != nil {
			t.Errorf("the gate runs: %v", err)
		}

		rig = ungated(t)
		if err := rig.Driver.CheckGate(ctx, rig.Spec); !errors.Is(err, seat.ErrNoGate) {
			t.Errorf("no gate runs: %v", err)
		}
	})
}
