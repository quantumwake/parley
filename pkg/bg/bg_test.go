package bg

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/seat"
	"github.com/quantumwake/parley/pkg/store"
)

var errNet = errors.New("the network is away")

// flaky fails the next calls. lost writes the row and fails all the same.
type flaky struct {
	*store.Fake
	scans, appends, lost int
}

func (f *flaky) Scan(ctx context.Context, ns string, from, to store.Position) iter.Seq2[event.Event, error] {
	if f.scans > 0 {
		f.scans--
		return func(yield func(event.Event, error) bool) { yield(event.Event{}, errNet) }
	}

	return f.Fake.Scan(ctx, ns, from, to)
}

func (f *flaky) Append(ctx context.Context, ns string, es []event.Event, sync bool) (store.Position, error) {
	if f.appends > 0 {
		f.appends--
		return 0, errNet
	}

	pos, err := f.Fake.Append(ctx, ns, es, sync)
	if f.lost > 0 {
		f.lost--
		return 0, errNet
	}

	return pos, err
}

type room struct {
	t    *testing.T
	st   *flaky
	chs  []Channel
	file File
}

func newRoom(t *testing.T, names ...string) *room {
	r := &room{t: t, st: &flaky{Fake: store.NewFake()}, file: File(filepath.Join(t.TempDir(), "f.json"))}
	for _, name := range names {
		ns, err := r.st.Open(t.Context(), name, nil)
		if err != nil {
			t.Fatal(err)
		}

		r.chs = append(r.chs, Channel{ID: ns.ID, Name: name})
	}

	return r
}

func (r *room) say(ch int, to, text string, change ...func(*event.Event)) string {
	r.t.Helper()
	content, _ := json.Marshal(map[string]string{"text": text})
	e := event.Event{ID: event.NewID(), TSMs: 1, Source: event.SourceClaudeCode, Kind: event.KindPostComment,
		To: to, By: "acct-dana", Identity: "acct-dana", Participant: "dana", SessionID: "s-dana", Content: content}
	for _, c := range change {
		c(&e)
	}

	if _, err := r.st.Fake.Append(r.t.Context(), r.chs[ch].ID, []event.Event{e}, false); err != nil {
		r.t.Fatal(err)
	}

	return e.ID
}

// inbox is a new Inbox, as after a restart.
func (r *room) inbox() *Inbox {
	r.t.Helper()
	in := &Inbox{Store: r.st, Channels: r.chs, File: r.file, poll: time.Millisecond, patience: 50 * time.Millisecond}
	if err := in.Open(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}

	return in
}

func (r *room) next(in *Inbox) seat.Post {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 5*time.Second)
	defer cancel()
	p, err := in.Next(ctx)
	if err != nil {
		r.t.Fatal(err)
	}

	return p
}

func (r *room) nothing(in *Inbox) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Millisecond)
	defer cancel()
	if p, err := in.Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
		r.t.Fatalf("got the post %+v, %v; want none", p, err)
	}
}

func (r *room) done(in *Inbox, id string) {
	r.t.Helper()
	if err := in.Done(r.t.Context(), id); err != nil {
		r.t.Fatal(err)
	}
}

func TestInboxGivesAPostUntilItIsDone(t *testing.T) {
	r := newRoom(t, "a", "b")
	r.say(0, "scout", "before the agent came")
	in := r.inbox()
	r.nothing(in)

	r.say(0, "", "for nobody")
	first, second := r.say(0, "scout", "one"), r.say(1, "scout", "two")
	for range 2 { // again, and again after a restart
		if p := r.next(in); p.ID != first || p.Text != "one" || p.Channel != "a" {
			t.Fatalf("got %+v", p)
		}

		in = r.inbox()
	}

	r.done(in, second) // was not given
	if p := r.next(in); p.ID != first {
		t.Fatalf("the wrong id ended the post: %+v", p)
	}

	r.done(r.inbox(), first) // a runner that takes up a turn never called Next
	in = r.inbox()
	if p := r.next(in); p.ID != second || p.Channel != "b" {
		t.Fatalf("got %+v", p)
	}

	r.done(in, second)
	r.nothing(in)
	r.nothing(r.inbox())
}

func TestTheWriterIsWhoTheServerSays(t *testing.T) {
	r := newRoom(t, "a")
	in := r.inbox()
	rules := seat.Rules{Name: "scout", Session: "s-scout"}
	for _, c := range []struct {
		name   string
		change func(*event.Event)
		who    string
		wakes  bool
	}{
		{"stamped", func(*event.Event) {}, "acct-dana", true},
		{"the row claims another", func(e *event.Event) { e.Identity = "acct-owner" }, "acct-dana", true},
		{"no stamp", func(e *event.Event) { e.By = "" }, "", false},
		{"an empty stamp", func(e *event.Event) { e.By = "  " }, "", false},
		{"in copy", func(e *event.Event) { e.To, e.CC = "bo", event.CC{"scout"} }, "acct-dana", true},
		{"a reply, for another", func(e *event.Event) { e.To, e.ReplyTo = "bo", event.NewID() }, "acct-dana", false},
		{"to everyone", func(e *event.Event) { e.To = "everyone" }, "acct-dana", false},
		{"named in the text only", func(e *event.Event) { e.To, e.Content = "bo", json.RawMessage(`{"text":"@scout"}`) }, "acct-dana", false},
	} {
		id := r.say(0, "scout", "hello", c.change)
		p := r.next(in)
		if wakes, why := rules.Wakes(p); p.ID != id || p.Identity != c.who || wakes != c.wakes {
			t.Errorf("%s: identity %q, wakes %v (%s)", c.name, p.Identity, wakes, why)
		}

		r.done(in, id)
	}

	r.say(0, "", "a reply to the agent", func(e *event.Event) { e.ReplyTo = event.NewID() })
	r.nothing(in)
}

func TestInboxWaitsForAChannelThatIsAway(t *testing.T) {
	r := newRoom(t, "a")
	in := r.inbox()
	id := r.say(0, "scout", "one")
	r.st.scans = 3
	if p := r.next(in); p.ID != id {
		t.Fatalf("got %+v", p)
	}

	r.done(in, id)
	r.st.scans = 1 << 30
	if _, err := in.Next(t.Context()); !errors.Is(err, errNet) {
		t.Fatalf("a channel that stays away: %v", err)
	}
}

func (r *room) rows() (rows []event.Event) {
	for e, err := range r.st.Fake.Scan(r.t.Context(), r.chs[0].ID, 0, 0) {
		if err != nil {
			r.t.Fatal(err)
		}

		rows = append(rows, e)
	}

	return rows
}

func (r *room) outbox() Outbox {
	return Outbox{Store: r.st, Channels: r.chs, File: r.file, Name: "scout", Identity: "acct-scout", Session: "s-scout", wait: time.Millisecond}
}

func TestAnAnswerIsPostedOnce(t *testing.T) {
	for name, fault := range map[string]func(*flaky){
		"no fault":                       func(*flaky) {},
		"nothing was written":            func(f *flaky) { f.appends = 2 },
		"written, and the reply is lost": func(f *flaky) { f.lost = 1 },
		"the look fails too":             func(f *flaky) { f.lost, f.scans = 1, 2 },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRoom(t, "a")
			m := seat.Message{ID: event.NewID(), ReplyTo: event.NewID(), Channel: "a", Kind: seat.Answer, Text: "done, @bo"}
			fault(r.st)
			for range 2 { // again after a restart, which did not see the first
				if err := r.outbox().Post(t.Context(), m); err != nil {
					t.Fatal(err)
				}

				r.say(0, "", "another post")
			}

			var mine []event.Event
			for _, e := range r.rows() {
				if e.ID == m.ID {
					mine = append(mine, e)
				}
			}

			if len(mine) != 1 {
				t.Fatalf("%d rows of one message", len(mine))
			}

			if e := mine[0]; e.To != "" || len(e.CC) != 0 || e.ReplyTo != m.ReplyTo || e.Participant != "scout" || e.SessionID != "s-scout" || e.Kind != event.KindPostAnswer {
				t.Fatalf("the row is %+v", e)
			}
		})
	}
}

func TestOutboxRefuses(t *testing.T) {
	r := newRoom(t, "a")
	m := seat.Message{ID: event.NewID(), ReplyTo: event.NewID(), Channel: "other", Kind: seat.Answer, Text: "x"}
	if err := r.outbox().Post(t.Context(), m); err == nil || len(r.rows()) != 0 {
		t.Fatalf("posted to a channel that the agent does not follow: %v", err)
	}

	m.Channel = "a"
	r.st.appends = 1 << 30
	if err := r.outbox().Post(t.Context(), m); !errors.Is(err, errNet) {
		t.Fatalf("a channel that stays away: %v", err)
	}
}

func TestALongAnswerIsCut(t *testing.T) {
	r := newRoom(t, "a")
	m := seat.Message{ID: event.NewID(), Channel: "a", Kind: seat.Trouble, Text: strings.Repeat("\x01", 1<<20)}
	if err := r.outbox().Post(t.Context(), m); err != nil {
		t.Fatal(err)
	}

	if e := r.rows()[0]; !strings.Contains(string(e.Content), "parley cut the rest") || e.Kind != event.KindPostStatus {
		t.Fatalf("kind %s, %d bytes", e.Kind, len(e.Content))
	}
}

func TestRecordSurvives(t *testing.T) {
	rec := Record{File: File(filepath.Join(t.TempDir(), "record.json"))}
	if got, err := rec.Load(t.Context()); err != nil || got.Begun {
		t.Fatalf("a new agent: %+v, %v", got, err)
	}

	want := seat.Record{Name: "scout", Session: "s", Begun: true, Working: &seat.Post{ID: "p"}, Handled: []string{"q"}}
	if err := rec.Save(t.Context(), want); err != nil {
		t.Fatal(err)
	}

	got, err := rec.Load(t.Context())
	if err != nil || got.Name != "scout" || !got.Begun || got.Working == nil || got.Working.ID != "p" || len(got.Handled) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}

	left, _ := filepath.Glob(filepath.Join(filepath.Dir(string(rec.File)), ".new-*"))
	if len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

func TestAWriterThatIsBarredDoesNotWake(t *testing.T) {
	r := newRoom(t, "a")
	in := r.inbox()
	in.Bar = func(e event.Event) string {
		if e.Participant == "slack:dana" {
			return "may only talk"
		}

		return ""
	}
	rules := seat.Rules{Name: "scout", Session: "s-scout"}
	for from, want := range map[string]bool{"slack:dana": false, "bo": true} {
		// A thread reply in Slack goes to the session.
		id := r.say(0, "s-scout", "do it", func(e *event.Event) { e.Participant = from })
		p := r.next(in)
		if wakes, why := rules.Wakes(p); wakes != want || !wakes && why != "may only talk" {
			t.Errorf("%s: wakes %v, %q", from, wakes, why)
		}

		r.done(in, id)
	}
}
