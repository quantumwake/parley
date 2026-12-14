package plugin

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/store"
)

// A carry that is stopped after any step is finished by the next start, and
// ends as the carry that was never stopped: the same state, said once.
func TestAStoppedCarryIsFinishedAtTheNextStart(t *testing.T) {
	// Count the steps of a whole carry.
	steps := 0
	prev := carryStop
	t.Cleanup(func() { carryStop = prev })
	carryStop = func(string) bool { steps++; return false }
	w := newCarryWorld(t)
	w.seatedOld()
	w.carry()
	want := carryNotice(w.cur)
	if steps < 4 {
		t.Fatalf("only %d steps seen", steps)
	}

	for stopAt := 1; stopAt <= steps; stopAt++ {
		w := newCarryWorld(t)
		a, b, _ := w.seatedOld()
		n := 0
		carryStop = func(string) bool { n++; return n == stopAt }
		w.carry()
		carryStop = func(string) bool { return false }
		if got := carryNotice(w.cur); got != "" {
			t.Fatalf("stop %d: said something before the carry was done: %q", stopAt, got)
		}

		w.carry() // the next start
		if !rewakeArmed(w.cur) || Participant(w.cur) != "champion" {
			t.Fatalf("stop %d: armed=%v handle=%q", stopAt, rewakeArmed(w.cur), Participant(w.cur))
		}

		got := idsOf(Subscriptions(w.cur))
		if len(got) != 2 || !(got[0] == a || got[1] == a) || !(got[0] == b || got[1] == b) {
			t.Fatalf("stop %d: follows %v", stopAt, got)
		}

		if text := carryNotice(w.cur); text != want {
			t.Fatalf("stop %d: told %q, want %q", stopAt, text, want)
		}
	}
}

// A decision made after the stop is not undone by finishing the carry.
func TestFinishingAStoppedCarryKeepsALaterDisarm(t *testing.T) {
	w := newCarryWorld(t)
	w.seatedOld()
	carryStop = func(step string) bool { return step == "handle" }
	t.Cleanup(func() { carryStop = func(string) bool { return false } })
	w.carry()
	carryStop = func(string) bool { return false }
	if err := Disarm(w.cur); err != nil {
		t.Fatal(err)
	}

	w.carry()
	if markerSet(armedPath(w.cur)) {
		t.Fatal("finishing the carry armed a disarmed session")
	}

	if strings.Contains(carryNotice(w.cur), "kept armed") {
		t.Fatal("it says it kept armed")
	}
}

// A directory that does not answer is not "not readable": the channel is
// tried again after a wait, and given up on only after a day.
func TestAnOutageDoesNotLoseChannelsForGood(t *testing.T) {
	w := newCarryWorld(t)
	a := w.channel("alpha", 2)
	carryFollow(t, w.old, "alpha", a, "full", 1)
	carryAge(t, w.old, time.Hour)
	prev, clock := carryStore, carryNow
	t.Cleanup(func() { carryStore, carryNow = prev, clock })
	builds := 0
	carryStore = func(Env) (store.Store, error) { builds++; return brokenHead{w.st}, nil }
	w.carry()
	for i := 0; i < 20; i++ { // Stops and rewake hooks in a busy hour
		w.carry()
	}

	if builds != 1 {
		t.Fatalf("%d checks in the wait", builds)
	}

	// Many tries over the day: still kept.
	for h := 1; h <= 23; h++ {
		at := clock().Add(time.Duration(h) * time.Hour)
		carryNow = func() time.Time { return at }
		w.carry()
	}

	if note, _ := readCarried(w.cur); len(note.Retry) != 1 || note.GaveUp != 0 {
		t.Fatalf("note %+v", note)
	}

	// After a day: given up, and said so, not called "not readable".
	at := clock().Add(25 * time.Hour)
	carryNow = func() time.Time { return at }
	w.carry()
	got := carryNotice(w.cur)
	if !strings.Contains(got, "Not checked within 24 hours, so not followed: 1 channel.") || strings.Contains(got, "Not readable") {
		t.Fatalf("notice %q", got)
	}
}

// A laptop that sleeps over the weekend after one failed check: the next
// start checks once more before it gives up.
func TestALongSleepStillGetsALastCheck(t *testing.T) {
	w := newCarryWorld(t)
	a := w.channel("alpha", 2)
	carryFollow(t, w.old, "alpha", a, "full", 1)
	carryAge(t, w.old, time.Hour)
	prev, clock := carryStore, carryNow
	t.Cleanup(func() { carryStore, carryNow = prev, clock })
	carryStore = func(Env) (store.Store, error) { return brokenHead{w.st}, nil }
	w.carry()

	carryStore = prev // the directory answers again
	at := clock().Add(60 * time.Hour)
	carryNow = func() time.Time { return at }
	w.carry()
	if got := idsOf(Subscriptions(w.cur)); len(got) != 1 || got[0] != a {
		t.Fatalf("follows %v after the sleep", got)
	}

	if note, _ := readCarried(w.cur); note.GaveUp != 0 || len(note.Retry) != 0 {
		t.Fatalf("note %+v", note)
	}
}

// A clock that was ahead at the first check does not block the next one.
func TestAWrongClockDoesNotBlockTheNextCheck(t *testing.T) {
	w := newCarryWorld(t)
	a := w.channel("alpha", 2)
	carryFollow(t, w.old, "alpha", a, "full", 1)
	carryAge(t, w.old, time.Hour)
	prev, clock := carryStore, carryNow
	t.Cleanup(func() { carryStore, carryNow = prev, clock })
	ahead := clock().Add(30 * 24 * time.Hour)
	carryNow = func() time.Time { return ahead }
	carryStore = func(Env) (store.Store, error) { return brokenHead{w.st}, nil }
	w.carry()

	carryStore, carryNow = prev, clock
	w.carry()
	if got := idsOf(Subscriptions(w.cur)); len(got) != 1 || got[0] != a {
		t.Fatalf("follows %v after the clock was corrected", got)
	}
}

// The user's last decision wins on the way back.
func TestADisarmAndALeaveInTheNewProfileWinOnTheWayBack(t *testing.T) {
	w := newCarryWorld(t)
	a, b, _ := w.seatedOld()
	w.carry()
	_ = carryNotice(w.cur)

	// In the new profile the user disarms and leaves alpha, later than the
	// old profile's last change.
	if err := Disarm(w.cur); err != nil {
		t.Fatal(err)
	}

	if err := Leave(w.cur, "alpha", &discard{}); err != nil {
		t.Fatal(err)
	}

	// Back to the legacy profile: its own state is older.
	carryProfileState(context.Background(), w.old)
	if markerSet(armedPath(w.old)) || !markerSet(disarmedPath(w.old)) {
		t.Fatal("the disarm made in the new profile did not follow")
	}

	got := idsOf(Subscriptions(w.old))
	if len(got) < 1 {
		t.Fatalf("follows %v", got)
	}

	for _, id := range got {
		if id == a {
			t.Fatal("a channel left in the new profile is followed again")
		}
	}

	if _, ok := subOfID(Subscriptions(w.old), b); !ok {
		t.Fatal("a channel left alone was dropped")
	}

	text := carryNotice(w.old)
	if !strings.Contains(text, "disarmed here") || !strings.Contains(text, "left here too") {
		t.Fatalf("notice %q", text)
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
