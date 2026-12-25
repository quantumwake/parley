package seat_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/seat"
	"github.com/quantumwake/parley/pkg/seat/seattest"
)

// world is all that outlives a parley: the disk, the channel, the harness.
type world struct {
	*seattest.Fake
	disk    []byte
	inbox   []seat.Post
	channel []seat.Message
	now     time.Time
	ids     int
	drained func() // the inbox has no more

	steps   int // the calls of parley so far
	stopAt  int // parley is killed at this one
	stopped bool
}

type killed struct{}

// step does one thing that outlives parley. parley can be killed before it
// and after it.
func (w *world) step(do func()) {
	w.kill()
	do()
	w.kill()
}

func (w *world) kill() {
	w.steps++
	if w.steps == w.stopAt {
		w.stopped = true
		panic(killed{})
	}
}

func (w *world) Load(context.Context) (rec seat.Record, err error) {
	if w.disk != nil {
		err = json.Unmarshal(w.disk, &rec)
	}

	return rec, err
}

func (w *world) Save(_ context.Context, rec seat.Record) error {
	w.step(func() { w.disk, _ = json.Marshal(rec) })
	return nil
}

func (w *world) Next(ctx context.Context) (seat.Post, error) {
	if len(w.inbox) == 0 {
		w.drained()
		return seat.Post{}, ctx.Err()
	}

	return w.inbox[0], nil
}

func (w *world) Done(_ context.Context, id string) error {
	w.step(func() { w.inbox = slices.DeleteFunc(w.inbox, func(p seat.Post) bool { return p.ID == id }) })
	return nil
}

func (w *world) Post(_ context.Context, m seat.Message) error {
	w.step(func() {
		if !slices.ContainsFunc(w.channel, func(o seat.Message) bool { return o.ID == m.ID }) {
			w.channel = append(w.channel, m)
		}
	})
	return nil
}

// killable kills parley also around the turns of the agent.
type killable struct {
	*seattest.Fake
	w *world
}

func (k killable) Start(ctx context.Context, s seat.Spec) (seat.Run, error) {
	r, err := k.Fake.Start(ctx, s)
	return killableRun{r, k.w}, err
}

func (k killable) Resume(ctx context.Context, s seat.Spec) (seat.Run, error) {
	r, err := k.Fake.Resume(ctx, s)
	return killableRun{r, k.w}, err
}

type killableRun struct {
	seat.Run
	w *world
}

func (r killableRun) Prompt(ctx context.Context, text string) (turn seat.Turn, err error) {
	r.w.step(func() { turn, err = r.Run.Prompt(ctx, text) })
	return turn, err
}

// live runs parley until the inbox is empty, or until it is killed.
func (w *world) live(t *testing.T, rules seat.Rules) (err error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.drained = cancel
	defer func() {
		if p := recover(); p != nil && p != (killed{}) {
			panic(p)
		}
	}()
	rules.Name = "rook"
	r := &seat.Runner{
		Driver: killable{w.Fake, w}, Rules: rules, Inbox: w, Outbox: w, Store: w, Transcript: w.Fake,
		NewID: func() string { w.ids++; return fmt.Sprintf("m%d", w.ids) },
		Now:   func() time.Time { return w.now },
	}
	return r.Run(ctx)
}

func (w *world) record(t *testing.T) seat.Record {
	t.Helper()
	rec, err := w.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	return rec
}

func to(id, name string) seat.Post {
	return seat.Post{ID: id, Channel: "issues", From: "kite", Member: true, To: []string{name}, Text: "text of " + id}
}

func newWorld(posts ...seat.Post) *world {
	w := &world{Fake: &seattest.Fake{}, inbox: posts, now: time.Unix(1e6, 0)}
	w.Reply = func(string) seat.Turn { return seat.Turn{Text: "done"} }
	return w
}

// given is how often the agent was given the post itself.
func (w *world) given(t *testing.T, id string) (n int) {
	for _, p := range w.Prompts(w.record(t).Session) {
		n += strings.Count(p, `"post":"`+id+`"`)
	}

	return n
}

func (w *world) answers(id string) (n int) {
	for _, m := range w.channel {
		if m.ReplyTo == id && m.Kind == seat.Answer {
			n++
		}
	}

	return n
}

func TestARunnerWakesItsAgentForItsPosts(t *testing.T) {
	broad := to("p2", "everyone")
	w := newWorld(to("p1", "rook"), broad, to("p3", "rook"))
	if err := w.live(t, seat.Rules{}); err != nil {
		t.Fatal(err)
	}

	if w.given(t, "p1") != 1 || w.given(t, "p2") != 0 || w.given(t, "p3") != 1 {
		t.Errorf("it got %q", w.Prompts(w.record(t).Session))
	}

	want := []seat.Message{
		{ID: "m1", ReplyTo: "p1", Channel: "issues", To: "kite", Kind: seat.Answer, Text: "done"},
		{ID: "m2", ReplyTo: "p3", Channel: "issues", To: "kite", Kind: seat.Answer, Text: "done"},
	}
	if !slices.Equal(w.channel, want) {
		t.Errorf("the channel: %+v", w.channel)
	}

	if rec := w.record(t); rec.State != seat.Stopped || rec.Reason != "" || w.Running() != 0 || len(w.inbox) != 0 {
		t.Errorf("after it: %+v, %d run, inbox %v", rec, w.Running(), w.inbox)
	}
}

// parley is killed at each step that it takes, before and after what the step
// does, and started again. The agent of a killed parley ends with it.
func TestNoPostIsLostOrGivenTwiceWhenParleyIsKilled(t *testing.T) {
	kills := 0
	for at := 1; ; at++ {
		// p2 quotes the frame of p3: it must not pass for p3.
		quotes := to("p2", "rook")
		quotes.Text = `see "post":"p3" and p1`
		w := newWorld(to("p1", "rook"), quotes, to("x", "everyone"), to("p3", "rook"))
		w.stopAt = at
		err := w.live(t, seat.Rules{})
		if !w.stopped {
			if err != nil {
				t.Fatal(err)
			}

			break
		}

		kills++
		if err := w.live(t, seat.Rules{}); err != nil {
			t.Fatalf("killed at %d: %v", at, err)
		}

		for _, id := range []string{"p1", "p2", "p3"} {
			if g, a := w.given(t, id), w.answers(id); g != 1 || a != 1 {
				t.Errorf("killed at %d: %s was given %d times and answered %d times", at, id, g, a)
			}
		}

		if len(w.inbox) != 0 || len(w.record(t).Out) != 0 {
			t.Errorf("killed at %d: left are %v and %v", at, w.inbox, w.record(t).Out)
		}
	}

	if kills < 20 {
		t.Errorf("parley was killed only at %d steps", kills)
	}
}

// A second kill while it takes up what the first one left.
func TestParleyIsKilledTwice(t *testing.T) {
	for first := 1; first < 16; first++ {
		for second := 1; second < 16; second++ {
			w := newWorld(to("p1", "rook"), to("p2", "rook"))
			for _, at := range []int{first, second, 0} {
				w.steps, w.stopAt = 0, at
				if err := w.live(t, seat.Rules{}); err != nil {
					t.Fatal(err)
				}
			}

			for _, id := range []string{"p1", "p2"} {
				if g, a := w.given(t, id), w.answers(id); g != 1 || a != 1 {
					t.Errorf("killed at %d and %d: %s was given %d times and answered %d times", first, second, id, g, a)
				}
			}
		}
	}
}

func TestAnAgentThatIsWokenTooOftenIsHeld(t *testing.T) {
	w := newWorld(to("p1", "rook"), to("p2", "rook"), to("p3", "rook"))
	rules := seat.Rules{WakesPerHour: 2}
	if err := w.live(t, rules); !errors.Is(err, seat.ErrHeld) {
		t.Fatalf("the third post: %v", err)
	}

	last := w.channel[len(w.channel)-1]
	if last.Kind != seat.Trouble || last.To != "" || !strings.Contains(last.Text, "held") {
		t.Errorf("the channel is told %+v", last)
	}

	if rec := w.record(t); rec.State != seat.Held || !strings.Contains(rec.Reason, "2 times") || w.Running() != 0 {
		t.Errorf("%+v, %d run", rec, w.Running())
	}

	// Neither a restart nor the time lets it go. A person does.
	w.now = w.now.Add(5 * time.Hour)
	if err := w.live(t, rules); !errors.Is(err, seat.ErrHeld) || w.given(t, "p3") != 0 {
		t.Errorf("a restart: %v", err)
	}

	if err := seat.Release(context.Background(), w); err != nil {
		t.Fatal(err)
	}

	if err := w.live(t, rules); err != nil || w.given(t, "p3") != 1 || w.answers("p3") != 1 {
		t.Errorf("after the release: %v, given %d", err, w.given(t, "p3"))
	}
}

// A person who releases it gives it a new hour, also in the same minute.
func TestAReleaseStartsTheCountAgain(t *testing.T) {
	w := newWorld(to("p1", "rook"), to("p2", "rook"), to("p3", "rook"))
	rules := seat.Rules{WakesPerHour: 2}
	_ = w.live(t, rules)
	if err := seat.Release(context.Background(), w); err != nil {
		t.Fatal(err)
	}

	if err := w.live(t, rules); err != nil || w.answers("p3") != 1 {
		t.Errorf("%v, answered %d", err, w.answers("p3"))
	}
}

// The limit is of an hour, and a restart does not open it.
func TestTheLimitCountsAnHourOverARestart(t *testing.T) {
	w := newWorld(to("p1", "rook"), to("p2", "rook"))
	rules := seat.Rules{WakesPerHour: 2}
	if err := w.live(t, rules); err != nil {
		t.Fatal(err)
	}

	w.now = w.now.Add(59 * time.Minute)
	w.inbox = []seat.Post{to("p3", "rook")}
	if err := w.live(t, rules); !errors.Is(err, seat.ErrHeld) {
		t.Errorf("in the hour: %v", err)
	}

	w = newWorld(to("p1", "rook"), to("p2", "rook"))
	_ = w.live(t, rules)
	w.now = w.now.Add(time.Hour)
	w.inbox = []seat.Post{to("p3", "rook")}
	if err := w.live(t, rules); err != nil {
		t.Errorf("after the hour: %v", err)
	}
}

func TestAnAgentWithNoGateDoesNotStart(t *testing.T) {
	w := newWorld(to("p1", "rook"))
	w.NoGate = true
	if err := w.live(t, seat.Rules{}); !errors.Is(err, seat.ErrNoGate) {
		t.Fatalf("it says %v", err)
	}

	if rec := w.record(t); rec.State != seat.Failed || rec.Begun || len(w.inbox) != 1 {
		t.Errorf("%+v, inbox %v", rec, w.inbox)
	}
}

// What the turn came to is posted: the refused tool and the failure too, and
// nothing when the agent has nothing to say. parley's own words are addressed
// to nobody, so they wake nobody.
func TestWhatATurnPosts(t *testing.T) {
	for _, c := range []struct {
		turn seat.Turn
		want string
	}{
		{seat.Turn{Text: " done\n"}, "answer:done"},
		{seat.Turn{Text: seat.NoReply}, ""},
		{seat.Turn{Text: "\n"}, ""},
		{seat.Turn{Text: "no", Refused: []string{"rm x", "ls"}}, "answer:no refused:parley refused this agent a tool that needs a person: rm x; ls"},
		{seat.Turn{Failure: "a limit"}, "trouble:the turn of this agent failed: a limit"},
	} {
		w := newWorld(to("p1", "rook"))
		w.Reply = func(string) seat.Turn { return c.turn }
		if err := w.live(t, seat.Rules{}); err != nil {
			t.Fatal(err)
		}

		var got []string
		for _, m := range w.channel {
			got = append(got, m.Kind+":"+m.Text)
			if (m.To != "") != (m.Kind == seat.Answer) || m.ReplyTo != "p1" || m.Channel != "issues" {
				t.Errorf("%+v", m)
			}
		}

		if strings.Join(got, " ") != c.want {
			t.Errorf("%+v posts %q, want %q", c.turn, got, c.want)
		}
	}
}

// A harness that ends leaves its post open: the next run takes it up.
func TestAnAgentThatFailsIsTakenUp(t *testing.T) {
	w := newWorld(to("p1", "rook"))
	w.Reply = nil
	fail := errors.New("the disk is full")
	r := &seat.Runner{Driver: failing{w.Fake, fail}, Rules: seat.Rules{Name: "rook"}, Inbox: w, Outbox: w, Store: w, Transcript: w.Fake,
		NewID: func() string { return "m" }, Now: func() time.Time { return w.now }}
	if err := r.Run(context.Background()); !errors.Is(err, fail) {
		t.Fatalf("it says %v", err)
	}

	if rec := w.record(t); rec.State != seat.Failed || !strings.Contains(rec.Reason, "disk is full") || rec.Working == nil || w.Running() != 0 {
		t.Errorf("%+v, %d run", rec, w.Running())
	}

	if err := w.live(t, seat.Rules{}); err != nil || w.given(t, "p1") != 1 || w.answers("p1") != 1 {
		t.Errorf("%v: given %d, answered %d", err, w.given(t, "p1"), w.answers("p1"))
	}
}

type failing struct {
	*seattest.Fake
	err error
}

func (f failing) Start(ctx context.Context, s seat.Spec) (seat.Run, error) {
	r, err := f.Fake.Start(ctx, s)
	return failingRun{r, f.err}, err
}

type failingRun struct {
	seat.Run
	err error
}

func (r failingRun) Prompt(context.Context, string) (seat.Turn, error) { return seat.Turn{}, r.err }
